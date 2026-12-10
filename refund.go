package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type stripeRefund struct {
	ID            string `json:"id"`
	PaymentIntent string `json:"payment_intent"`
	Amount        int64  `json:"amount"`
	Currency      string `json:"currency"`
	Status        string `json:"status"`
}

type refundRow struct {
	ID, Status, SyncStatus, Result string
	Amount                         int64
	UpdatedAt                      time.Time
}

const paidOrders = "FROM orders WHERE NOT legacy AND status='completed'"
const subscriptionPurchaseSQL = "(period<>'' OR renewal OR coalesce(subscription_id,0)>0)"

func (o order) SubscriptionPurchase() bool {
	return o.Period != "" || o.Renewal || o.SubscriptionID > 0
}

type orderSupportLink struct{ URL, Label string }

func orderSupport(id int64, status string, legacy, subscription bool, subscriptionID int64, payment, prefix string) orderSupportLink {
	if legacy || status != "completed" {
		return orderSupportLink{}
	}
	if subscription {
		if subscriptionID > 0 {
			query := "subscription:" + strconv.FormatInt(subscriptionID, 10)
			return orderSupportLink{adminPageURL(prefix, "subscriptions", query, 1, 10), "管理订阅"}
		}
		return orderSupportLink{Label: "订阅记录待关联"}
	}
	if strings.HasPrefix(payment, "pi_") {
		return orderSupportLink{refundPageURL(prefix, id), "退款"}
	}
	return orderSupportLink{}
}

func (a *app) refundOrder(ctx context.Context, rawID string) (order, error) {
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id < 1 {
		return order{}, sql.ErrNoRows
	}
	return scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" "+paidOrders+
		" AND api_client_id IS NULL AND NOT "+subscriptionPurchaseSQL+" AND left(stripe_payment,3)='pi_' AND id=$1 AND ($2 OR test_mode)", id, a.prefix == ""))
}

func (a *app) refundStripe(ctx context.Context, test bool) (*app, error) {
	cfg, err := a.loadPaymentConfig(ctx)
	if err != nil {
		return nil, err
	}
	mode := "live"
	if test {
		mode = "test"
	}
	c := cfg.Credentials[mode]
	snapshot := *a
	snapshot.stripeKey, snapshot.stripeSecret = c.Key, c.Webhook
	if !snapshot.ready() || snapshot.isSandbox() != test {
		return nil, errors.New("Stripe mode unavailable")
	}
	return &snapshot, nil
}

func (a *app) refundPage(w http.ResponseWriter, r *http.Request) {
	o, err := a.refundOrder(r.Context(), r.URL.Query().Get("order_id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "找不到可退款的单次付款订单。订阅请前往订阅管理。", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "暂时无法读取订单。", http.StatusServiceUnavailable)
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `
		SELECT stripe_refund,amount,status,sync_status,last_result,updated_at
		FROM order_refunds WHERE order_id=$1 ORDER BY updated_at DESC,stripe_refund`, o.ID)
	if err != nil {
		http.Error(w, "暂时无法读取退款记录。", http.StatusServiceUnavailable)
		return
	}
	var refunds []refundRow
	for rows.Next() {
		var row refundRow
		if err = rows.Scan(&row.ID, &row.Amount, &row.Status, &row.SyncStatus, &row.Result, &row.UpdatedAt); err != nil {
			break
		}
		refunds = append(refunds, row)
	}
	rows.Close()
	if err != nil || rows.Err() != nil {
		http.Error(w, "暂时无法读取退款记录。", http.StatusServiceUnavailable)
		return
	}
	var payment struct {
		ID, Status, Currency string
		Charge               *struct {
			Amount         int64
			AmountRefunded int64 `json:"amount_refunded"`
		} `json:"latest_charge"`
	}
	stripe, err := a.refundStripe(r.Context(), o.TestMode)
	if err == nil {
		err = stripe.stripe(r.Context(), http.MethodGet, "payment_intents/"+url.PathEscape(o.Payment)+"?expand%5B%5D=latest_charge", nil, "", &payment)
	}
	var remaining int64
	var message string
	switch {
	case err != nil:
		message = "当前无法读取 Stripe 的可退金额。请稍后刷新。"
	case payment.ID != o.Payment || payment.Status != "succeeded" || payment.Currency != o.Currency || payment.Charge == nil || payment.Charge.Amount != o.Amount:
		message = "Stripe 付款记录与订单不符，暂无法发起退款。"
	default:
		remaining = max(0, payment.Charge.Amount-payment.Charge.AmountRefunded)
	}
	a.page(w, "admin", map[string]any{"View": "refund", "Order": o, "Refunds": refunds,
		"Remaining": remaining, "RefundError": message, "RequestKey": token(), "Submitted": r.URL.Query().Get("submitted") == "1"})
}

func refundPageURL(prefix string, id int64) string {
	return prefix + "/admin/refund?order_id=" + strconv.FormatInt(id, 10)
}

func (a *app) requestRefund(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	key := r.PostForm.Get("request_key")
	if !keyRE.MatchString(key) || r.PostForm.Get("confirm") != "1" {
		http.Error(w, "请先确认退款。", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	o, err := a.refundOrder(ctx, r.PostForm.Get("order_id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "找不到可退款的单次付款订单。订阅请前往订阅管理。", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "暂时无法读取订单。", http.StatusServiceUnavailable)
		return
	}
	amount, err := strconv.ParseInt(r.PostForm.Get("amount_minor"), 10, 64)
	if err != nil || amount < 1 || amount > o.Amount {
		http.Error(w, "退款金额无效。", http.StatusBadRequest)
		return
	}
	stripe, err := a.refundStripe(ctx, o.TestMode)
	if err != nil {
		http.Error(w, "Stripe 配置暂不可用。", http.StatusServiceUnavailable)
		return
	}
	observed := time.Now().UTC()
	refund, err := stripe.createStripeRefund(ctx, o, amount, key)
	if err != nil {
		log.Printf("refund order %d: %v", o.ID, err)
		http.Error(w, "Stripe 未确认退款。请在原确认页重试，或刷新查看退款记录。", http.StatusBadGateway)
		return
	}
	if refund.Amount != amount {
		log.Printf("refund order %d: Stripe returned a different refund amount", o.ID)
		http.Error(w, "Stripe 返回的退款金额与请求不一致，请核对 Stripe 记录。", http.StatusBadGateway)
		return
	}
	if err = a.recordRefund(ctx, o, refund, observed); err != nil {
		log.Printf("record refund for order %d: %v", o.ID, err)
		http.Error(w, "Stripe 已返回退款记录，支付站暂未保存。请在原确认页重试。", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, refundPageURL(a.prefix, o.ID)+"&submitted=1", http.StatusSeeOther)
}

func (a *app) createStripeRefund(ctx context.Context, o order, amount int64, key string) (stripeRefund, error) {
	var refund stripeRefund
	// Fix the amount across retries. Stripe enforces the refundable remainder.
	err := a.stripe(ctx, http.MethodPost, "refunds", url.Values{"payment_intent": {o.Payment}, "amount": {strconv.FormatInt(amount, 10)}},
		fmt.Sprintf("gopay-refund-%d-%s", o.ID, key), &refund)
	return refund, err
}

func (a *app) handleRefundEvent(ctx context.Context, raw json.RawMessage) error {
	var ref stripeRefund
	if err := json.Unmarshal(raw, &ref); err != nil {
		return err
	}
	if !strings.HasPrefix(ref.ID, "re_") {
		return errors.New("invalid Stripe refund reference")
	}
	if ref.PaymentIntent != "" {
		// Most Stripe accounts also process payments outside this site.
		var known bool
		err := a.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM orders WHERE stripe_payment=$1 AND test_mode=$2 AND NOT legacy)", ref.PaymentIntent, a.isSandbox()).Scan(&known)
		if err != nil || !known {
			return err
		}
	}
	observed := time.Now().UTC()
	var refund stripeRefund
	if err := a.stripe(ctx, http.MethodGet, "refunds/"+url.PathEscape(ref.ID), nil, "", &refund); err != nil {
		return err
	}
	o, err := scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE stripe_payment=$1 AND test_mode=$2 AND NOT legacy", refund.PaymentIntent, a.isSandbox()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return a.recordRefund(ctx, o, refund, observed)
}

func (a *app) recordRefund(ctx context.Context, o order, refund stripeRefund, observed time.Time) error {
	if !strings.HasPrefix(refund.ID, "re_") || refund.PaymentIntent != o.Payment ||
		refund.Currency != o.Currency || refund.Amount < 1 || refund.Amount > o.Amount || refund.Status == "" {
		return errors.New("refund does not match order")
	}
	syncStatus := "queued"
	if o.TestMode {
		syncStatus = "sandbox"
	}
	// A webhook and the initiating request may observe different Stripe states.
	_, err := a.db.ExecContext(ctx, `
		INSERT INTO order_refunds(stripe_refund,order_id,amount,status,observed_at,sync_status)
		VALUES($1,$2,$3,$4,$5,$6)
		ON CONFLICT(stripe_refund) DO UPDATE SET
			observed_at=EXCLUDED.observed_at,
			status=EXCLUDED.status,
			version=order_refunds.version+CASE WHEN order_refunds.status<>EXCLUDED.status THEN 1 ELSE 0 END,
			sync_status=CASE WHEN order_refunds.status<>EXCLUDED.status THEN EXCLUDED.sync_status ELSE order_refunds.sync_status END,
			attempts=CASE WHEN order_refunds.status<>EXCLUDED.status THEN 0 ELSE order_refunds.attempts END,
			next_at=CASE WHEN order_refunds.status<>EXCLUDED.status THEN now() ELSE order_refunds.next_at END,
			last_result=CASE WHEN order_refunds.status<>EXCLUDED.status THEN '' ELSE order_refunds.last_result END,
			updated_at=CASE WHEN order_refunds.status<>EXCLUDED.status THEN now() ELSE order_refunds.updated_at END
		WHERE order_refunds.order_id=EXCLUDED.order_id AND order_refunds.observed_at<EXCLUDED.observed_at
		  AND NOT (order_refunds.status IN ('succeeded','failed','canceled')
		           AND EXCLUDED.status IN ('pending','requires_action'))`,
		refund.ID, o.ID, refund.Amount, refund.Status, observed, syncStatus)
	return err
}

func (a *app) retryRefundSync(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PostForm.Get("order_id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "订单号无效。", http.StatusBadRequest)
		return
	}
	_, err = a.db.ExecContext(r.Context(), `
		UPDATE order_refunds SET sync_status='queued',attempts=0,next_at=now(),last_result=''
		WHERE order_id=$1 AND stripe_refund=$2 AND sync_status='failed'
		  AND EXISTS(SELECT 1 FROM orders WHERE id=$1 AND NOT test_mode)`, id, r.PostForm.Get("refund_id"))
	if err != nil {
		http.Error(w, "暂时无法重试。", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, refundPageURL(a.prefix, id), http.StatusSeeOther)
}

func refundStatusLabel(status string) string {
	switch status {
	case "succeeded":
		return "退款成功"
	case "pending":
		return "退款处理中"
	case "requires_action":
		return "退款待处理"
	case "failed":
		return "退款失败"
	case "canceled":
		return "退款已取消"
	default:
		return status
	}
}
