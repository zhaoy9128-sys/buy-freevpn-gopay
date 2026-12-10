package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var (
	errAPISubscriptionExists  = errors.New("payment API subscription already exists")
	errAPIPaymentInputChanged = errors.New("payment API input changed")
)

func validAPIInterval(interval string, count int) bool {
	var maxCount int
	switch interval {
	case "day":
		maxCount = 1095
	case "week":
		maxCount = 156
	case "month":
		maxCount = 36
	case "year":
		maxCount = 3
	}
	return count >= 1 && count <= maxCount
}

func (a *app) reservePaymentAPI(ctx context.Context, clientID string, body paymentAPIRequest, amount int64, interval string, count int) (order, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return order{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", clientID+"|request|"+body.RequestID); err != nil {
		return order{}, err
	}
	input := body.Phone + "|" + body.DeviceOS
	label := "payment-api-input:" + clientID + "/" + body.RequestID
	var id int64
	var test bool
	var saved []byte
	err = tx.QueryRowContext(ctx, `SELECT id,test_mode,api_input FROM orders
		WHERE api_client_id=$1 AND external_checkout_id=$2 AND NOT renewal ORDER BY id LIMIT 1`, clientID, body.RequestID).Scan(&id, &test, &saved)
	if err == nil {
		if a.prefix != "" && !test {
			return order{}, errAPIPaymentInputChanged
		}
		normalized := "|"
		if len(saved) != 0 {
			normalized, err = openSetting(saved, label)
			if err != nil {
				return order{}, err
			}
		}
		if input != normalized {
			return order{}, errAPIPaymentInputChanged
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		test = a.isSandbox()
		if interval != "" {
			buyer := clientID + "|subscription|" + strings.ToLower(body.Email) + "|" + body.ProductCode
			if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", buyer); err != nil {
				return order{}, err
			}
			var duplicate bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM orders o LEFT JOIN subscriptions s ON s.id=o.subscription_id
				WHERE o.api_client_id=$1 AND lower(o.email)=lower($2) AND o.product_slug=$3 AND o.test_mode=$4
				  AND o.period<>'' AND NOT o.renewal AND (o.status='pending' OR (o.status='completed' AND (
				    s.status IN ('active','trialing','past_due','unpaid','paused') OR s.next_payment>now()
				  )))
			)`, clientID, body.Email, body.ProductCode, test).Scan(&duplicate)
			if err != nil {
				return order{}, err
			}
			if duplicate {
				return order{}, errAPISubscriptionExists
			}
		}
		if input != "|" {
			saved, err = sealSetting(input, label)
			if err != nil {
				return order{}, err
			}
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,external_checkout_id,test_mode,payment_method,api_client_id,buyer_region,buyer_ip,api_requested_method,period,interval_count,device_id,api_input)
			VALUES($1,$2,$3,$4,$5,'web',$6,$7,$8,'',$9,$10,$11,$12,$13,$14,$15,$16) RETURNING id`,
			token(), body.ProductCode, body.Product, amount, body.Currency, body.Email, body.RequestID, test, clientID, body.Region, body.ClientIP, body.Method, interval, count, body.DeviceID, saved).Scan(&id)
		if err != nil {
			return order{}, err
		}
	} else {
		return order{}, err
	}
	o, err := scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1", id))
	if err != nil {
		return order{}, err
	}
	return o, tx.Commit()
}

func (a *app) cancelPaymentAPISubscription(w http.ResponseWriter, r *http.Request) {
	c := r.Context().Value(paymentAPIClientContext{}).(paymentAPIClient)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(w, 404, "subscription_not_found", "Subscription not found")
		return
	}
	ctx := r.Context()
	var method string
	var test bool
	var periodEnd sql.NullTime
	err = a.db.QueryRowContext(ctx, `SELECT o.payment_method,s.next_payment,o.test_mode FROM subscriptions s
		JOIN orders o ON o.id=s.initial_order_id WHERE s.id=$1 AND o.api_client_id=$2 AND ($3 OR o.test_mode) AND NOT o.legacy`, id, c.ID, a.prefix == "").Scan(&method, &periodEnd, &test)
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "subscription_not_found", "Subscription not found")
		return
	}
	if err != nil {
		apiError(w, 503, "storage_unavailable", "Unable to load subscription")
		return
	}
	var result subscriptionCancelResult
	switch method {
	case "stripe":
		snapshot, configErr := a.snapshotForOrderMode(ctx, test)
		if configErr != nil || !snapshot.ready() {
			apiError(w, 503, "not_configured", "Stripe is unavailable for this subscription environment")
			return
		}
		result, err = snapshot.cancelSubscriptionForOwner(ctx, id, "api:"+c.ID)
	case "dukpay":
		result, err = a.cancelDukPaySubscription(ctx, id, test)
	default:
		apiError(w, 409, "subscription_unavailable", "Subscription cannot be canceled")
		return
	}
	if err != nil {
		apiError(w, 502, "cancellation_unconfirmed", "Unable to confirm cancellation; retry this subscription")
		return
	}
	if result.EffectiveAt == "" && periodEnd.Valid {
		result.EffectiveAt = periodEnd.Time.UTC().Format(time.RFC3339)
	}
	respond(w, 200, map[string]any{"success": true, "data": map[string]any{
		"subscription_id": id, "payment_method": method, "status": result.Status,
		"auto_renew": false, "current_period_end": result.EffectiveAt,
	}})
}
