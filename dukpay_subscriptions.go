package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func dukPaySubscriptionInterval(period string, count int) string {
	if count == 1 {
		switch period {
		case "day", "week", "month", "year":
			return period
		}
	}
	if period == "month" {
		switch count {
		case 3:
			return "quarter"
		case 6:
			return "halfYear"
		}
	}
	return ""
}

func parseDukPaySubscriptionLink(raw []byte) (string, string, error) {
	var response struct {
		ID           string `json:"subscriptionId"`
		AuthURL      string `json:"authUrl"`
		ChannelAttrs struct {
			AuthURL string `json:"authUrl"`
		} `json:"channelAttrs"`
	}
	if json.Unmarshal(raw, &response) != nil || strings.TrimSpace(response.ID) == "" {
		return "", "", errors.New("invalid DukPay subscription response or missing subscription ID")
	}
	link := strings.TrimSpace(response.ChannelAttrs.AuthURL)
	if link == "" {
		link = strings.TrimSpace(response.AuthURL)
	}
	if !dukPayCheckoutURL(link) {
		return "", "", errors.New("DukPay did not return a valid subscription authorization link")
	}
	return response.ID, link, nil
}

func (a *app) createDukPaySubscription(ctx context.Context, o order, deviceOS string, cfg dukPayConfig) (string, error) {
	if o.TestMode == cfg.Live || o.Currency != "rub" || dukPaySubscriptionInterval(o.Period, o.Interval) == "" || o.Method != "dukpay" || o.APIRequestedMethod != "dukpay-subscription" || o.ClientIP == "" || (o.APIClient == "" && (o.ProductID == 0 || o.Scheme == "")) {
		return "", errors.New("DukPay requires a RUB subscription for this environment")
	}
	if _, err := a.db.ExecContext(ctx, "INSERT INTO dukpay_subscriptions(order_id) VALUES($1) ON CONFLICT DO NOTHING", o.ID); err != nil {
		return "", err
	}
	var account, link string
	if err := a.db.QueryRowContext(ctx, "SELECT coalesce(account_id,''),payment_url FROM dukpay_subscriptions WHERE order_id=$1", o.ID).Scan(&account, &link); err != nil {
		return "", err
	}
	if dukPayCheckoutURL(link) {
		return link, nil
	}
	account = dukPayUnscopedID(o.TestMode, account)
	business := "GS" + strconv.FormatInt(o.ID, 10)
	if account == "" {
		result, err := a.db.ExecContext(ctx, "UPDATE dukpay_subscriptions SET account_requested=true WHERE order_id=$1 AND NOT account_requested", o.ID)
		if err != nil {
			return "", err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return "", errors.New("DukPay account initialization is pending confirmation")
		}
		properties := dukPayProperties("TINKOFF_PAY", o.ClientIP, o.Name, "", "")
		if deviceOS == "Android" || deviceOS == "iOS" {
			properties["device"], properties["os"] = "mobile", deviceOS
		}
		device := o.Device
		if device == "" && o.Source == "web" {
			device = "web-" + o.Key[:min(32, len(o.Key))]
		}
		body := map[string]any{"businessNo": business + "-account", "country": "RUS", "currency": "RUB", "paymentMethod": "YOOMONEY",
			"authorizationMode": "NONE", "properties": properties, "deviceInfo": map[string]string{"deviceId": device, "ip": o.ClientIP}}
		raw, _, _, err := a.dukPayCall(ctx, cfg, "accountCreate", body)
		if err != nil {
			a.recordDukPaySubscriptionError(o.ID, err)
			return "", err
		}
		var response struct {
			AccountID string `json:"accountId"`
			Status    string `json:"status"`
		}
		if json.Unmarshal(raw, &response) != nil || response.AccountID == "" || response.Status != "success" {
			err := errors.New("DukPay did not return an authorized account for subscription setup")
			a.recordDukPaySubscriptionError(o.ID, err)
			return "", err
		}
		account = response.AccountID
		if _, err := a.db.ExecContext(ctx, "UPDATE dukpay_subscriptions SET account_id=$2,last_result='' WHERE order_id=$1", o.ID, dukPayScopedID(o.TestMode, account)); err != nil {
			return "", err
		}
	}
	result, err := a.db.ExecContext(ctx, "UPDATE dukpay_subscriptions SET subscription_requested=true WHERE order_id=$1 AND NOT subscription_requested", o.ID)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		_ = a.db.QueryRowContext(ctx, "SELECT payment_url FROM dukpay_subscriptions WHERE order_id=$1", o.ID).Scan(&link)
		if dukPayCheckoutURL(link) {
			return link, nil
		}
		return "", errors.New("DukPay subscription creation is pending confirmation")
	}
	request := map[string]any{
		"businessNo": business, "accountId": account, "amountType": "fixed",
		"amount": apiMoney(o.Amount), "interval": dukPaySubscriptionInterval(o.Period, o.Interval),
		"callbackUrl": a.dukPayWebhookURL(o.TestMode),
		"redirectUrl": a.receiptURL(o.Key),
	}
	raw, _, _, err := a.dukPayCall(ctx, cfg, "subscriptionCreate", request)
	if err != nil {
		a.recordDukPaySubscriptionError(o.ID, err)
		return "", err
	}
	providerID, authURL, err := parseDukPaySubscriptionLink(raw)
	if err != nil {
		a.recordDukPaySubscriptionError(o.ID, err)
		return "", err
	}
	result, err = a.db.ExecContext(ctx, "UPDATE dukpay_subscriptions SET provider_id=$2,payment_url=$3,last_result='' WHERE order_id=$1 AND (provider_id IS NULL OR provider_id=$2)", o.ID, dukPayScopedID(o.TestMode, providerID), authURL)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return "", errors.New("DukPay subscription response did not match the order")
	}
	return authURL, nil
}

func (a *app) recordDukPaySubscriptionError(id int64, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = a.db.ExecContext(ctx, "UPDATE dukpay_subscriptions SET last_result=$2 WHERE order_id=$1", id, cause.Error())
}

type dukPaySubscriptionCharge struct {
	AccountID      string          `json:"accountId"`
	SubscriptionID string          `json:"subscriptionId"`
	OrderNo        string          `json:"orderNo"`
	Amount         json.Number     `json:"amount"`
	Currency       string          `json:"currency"`
	Term           json.Number     `json:"termNo"`
	Status         string          `json:"status"`
	PeriodEnd      dukPayTimeValue `json:"planEndTime"`
}

// DukPay has returned period end values as either formatted dates or Unix
// timestamps. Accept both representations in subscription queries and callbacks.
type dukPayTimeValue string

func (v *dukPayTimeValue) UnmarshalJSON(raw []byte) error {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" {
		*v = ""
		return nil
	}
	if value[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return err
		}
		*v = dukPayTimeValue(text)
		return nil
	}
	if _, err := strconv.ParseInt(value, 10, 64); err != nil {
		return errors.New("invalid DukPay period end")
	}
	*v = dukPayTimeValue(value)
	return nil
}

func parseDukPayPeriodEnd(value dukPayTimeValue) (time.Time, error) {
	text := strings.TrimSpace(string(value))
	if timestamp, err := strconv.ParseInt(text, 10, 64); err == nil {
		if timestamp <= 0 {
			return time.Time{}, errors.New("invalid DukPay period end")
		}
		switch len(text) {
		case 10:
			return time.Unix(timestamp, 0).UTC(), nil
		case 13:
			return time.UnixMilli(timestamp).UTC(), nil
		default:
			return time.Time{}, errors.New("invalid DukPay period end")
		}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return parsed.UTC(), nil
	}
	if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", text, time.FixedZone("UTC+8", 8*3600)); err == nil {
		return parsed.UTC(), nil
	}
	return time.Time{}, errors.New("invalid DukPay period end")
}

func (a *app) applyDukPaySubscriptionCharge(ctx context.Context, charge dukPaySubscriptionCharge, test bool) error {
	if charge.Status != "success" {
		return nil
	}
	term, termErr := strconv.Atoi(charge.Term.String())
	amount, amountErr := parseDukPayAmount(charge.Amount.String())
	end, timeErr := parseDukPayPeriodEnd(charge.PeriodEnd)
	if termErr != nil || term < 1 || amountErr != nil || timeErr != nil || charge.AccountID == "" || charge.SubscriptionID == "" || charge.OrderNo == "" {
		return errors.New("invalid DukPay subscription charge")
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var initialID int64
	var localID sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT d.order_id,d.subscription_id FROM dukpay_subscriptions d JOIN orders o ON o.id=d.order_id WHERE d.account_id=$1 AND d.subscription_requested AND (d.provider_id IS NULL OR d.provider_id=$2) AND o.test_mode=$3 AND o.api_requested_method='dukpay-subscription' FOR UPDATE OF d", dukPayScopedID(test, charge.AccountID), dukPayScopedID(test, charge.SubscriptionID), test).Scan(&initialID, &localID)
	if err != nil {
		return err
	}
	o, err := scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND test_mode=$2 FOR UPDATE", initialID, test))
	if err != nil {
		return err
	}
	if o.Period == "" || o.Renewal || o.Legacy || o.Method != "dukpay" || o.APIRequestedMethod != "dukpay-subscription" || o.Amount != amount || strings.ToLower(charge.Currency) != o.Currency {
		return errors.New("DukPay subscription charge does not match its order")
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO dukpay_subscription_charges(order_id,term_no,provider_order) VALUES($1,$2,$3) ON CONFLICT(order_id,term_no) DO NOTHING", initialID, term, dukPayScopedID(test, charge.OrderNo))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		var saved string
		err := tx.QueryRowContext(ctx, "SELECT provider_order FROM dukpay_subscription_charges WHERE order_id=$1 AND term_no=$2", initialID, term).Scan(&saved)
		savedProviderOrder := dukPayUnscopedID(test, saved)
		currentProviderOrder := dukPayUnscopedID(test, charge.OrderNo)
		if err == nil && saved != dukPayScopedID(test, charge.OrderNo) && strings.HasPrefix(savedProviderOrder, "reconcile:") && !strings.HasPrefix(currentProviderOrder, "reconcile:") {
			var result sql.Result
			result, err = tx.ExecContext(ctx, `UPDATE dukpay_subscription_charges SET provider_order=$3 WHERE order_id=$1 AND term_no=$2 AND provider_order=$4`, initialID, term, dukPayScopedID(test, charge.OrderNo), saved)
			if err == nil {
				var updated int64
				updated, err = result.RowsAffected()
				if err == nil && updated == 1 {
					return tx.Commit()
				}
			}
		}
		if err == nil && saved != dukPayScopedID(test, charge.OrderNo) && strings.HasPrefix(currentProviderOrder, "reconcile:") && !strings.HasPrefix(savedProviderOrder, "reconcile:") {
			// The signed provider query and the verified callback can race. Once
			// the callback has recorded the real DukPay order number, the query's
			// synthetic reference is already covered by that committed term.
			return tx.Commit()
		}
		if err != nil || saved != dukPayScopedID(test, charge.OrderNo) {
			return errors.New("DukPay subscription term already recorded with a different order")
		}
		return tx.Commit()
	}
	if !localID.Valid {
		err = tx.QueryRowContext(ctx, "INSERT INTO subscriptions(initial_order_id,status,next_payment) VALUES($1,'active',$2) RETURNING id", initialID, end).Scan(&localID)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE dukpay_subscriptions SET provider_id=$2,subscription_id=$3 WHERE order_id=$1", initialID, dukPayScopedID(test, charge.SubscriptionID), localID.Int64)
		}
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE subscriptions SET next_payment=greatest(next_payment,$2) WHERE id=$1", localID.Int64, end)
	}
	if err != nil {
		return err
	}
	o.SubscriptionID = localID.Int64
	if term == 1 {
		_, err = tx.ExecContext(ctx, "UPDATE orders SET status='completed',gateway_reference=$2,subscription_id=$3,paid_at=now() WHERE id=$1", o.ID, "dukpay_"+charge.OrderNo, o.SubscriptionID)
	} else {
		err = tx.QueryRowContext(ctx, `INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,device_id,external_checkout_id,period,interval_count,status,payment_method,subscription_id,renewal,paid_at,test_mode,api_client_id,buyer_region,detected_region,gateway_reference,product_id,image,user_id,origin,scheme,catalog_product_code,allow_test_entitlements,recurring_amount)
			SELECT $1,product_slug,product_name,amount,currency,source,email,device_id,CASE WHEN api_client_id IS NULL THEN external_checkout_id ELSE '~'||external_checkout_id||'|'||$2 END,period,interval_count,'completed','dukpay',$3,true,now(),test_mode,api_client_id,buyer_region,detected_region,$2,product_id,image,user_id,origin,scheme,catalog_product_code,(test_mode AND allow_test_entitlements),recurring_amount
			FROM orders WHERE id=$4 RETURNING id`, token(), "dukpay_"+charge.OrderNo, o.SubscriptionID, initialID).Scan(&o.ID)
	}
	if err != nil {
		return err
	}
	if err = enqueueDeliveries(ctx, tx, o); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) cancelDukPaySubscription(ctx context.Context, id int64, test bool) (subscriptionCancelResult, error) {
	cfg, err := a.loadDukPayConfig(ctx, test, false)
	if err != nil {
		return subscriptionCancelResult{}, err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return subscriptionCancelResult{}, err
	}
	defer tx.Rollback()
	var providerID, status string
	var scheduled, catalog bool
	var end sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT d.provider_id,s.status,s.cancel_at_period_end,s.next_payment,o.api_client_id IS NULL FROM dukpay_subscriptions d
		JOIN subscriptions s ON s.id=d.subscription_id JOIN orders o ON o.id=d.order_id WHERE s.id=$1 AND o.test_mode=$2 FOR UPDATE OF s`, id, test).Scan(&providerID, &status, &scheduled, &end, &catalog)
	if err != nil {
		return subscriptionCancelResult{}, err
	}
	if !scheduled {
		_, _, _, err = a.dukPayCall(ctx, cfg, "subscriptionCancel", map[string]string{"subscriptionId": dukPayUnscopedID(test, providerID)})
		if err != nil {
			return subscriptionCancelResult{}, fmt.Errorf("DukPay cancellation: %w", err)
		}
		status = "canceled"
		if _, err = tx.ExecContext(ctx, "UPDATE subscriptions SET cancel_at_period_end=true,status=$2 WHERE id=$1", id, status); err != nil {
			return subscriptionCancelResult{}, err
		}
	}
	if catalog && !scheduled {
		if err = enqueueSubscriptionSync(ctx, tx, id); err != nil {
			return subscriptionCancelResult{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return subscriptionCancelResult{}, err
	}
	result := subscriptionCancelResult{Status: status, CancelAtPeriodEnd: true, AlreadyRequested: scheduled}
	if end.Valid {
		result.EffectiveAt = end.Time.UTC().Format(time.RFC3339)
	}
	return result, nil
}
