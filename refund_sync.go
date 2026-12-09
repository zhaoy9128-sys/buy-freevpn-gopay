package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

type refundNotification struct {
	Event string      `json:"event"`
	Site  catalogSite `json:"site"`
	Order struct {
		ID             int64  `json:"order_id"`
		SubscriptionID int64  `json:"subscription_id"`
		ProductKey     string `json:"product_key"`
		TransactionID  string `json:"transaction_id"`
		CheckoutSource string `json:"checkout_source"`
		BillingEmail   string `json:"billing_email"`
		TestMode       bool   `json:"test_mode"`
	} `json:"order"`
	Tracking struct {
		DeviceID string `json:"device_id"`
	} `json:"tracking"`
	Refund struct {
		ID        string    `json:"refund_id"`
		Status    string    `json:"status"`
		Amount    int64     `json:"amount_minor"`
		Currency  string    `json:"currency"`
		Version   int64     `json:"version"`
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"refund"`
}

func (a *app) runRefundSyncs() {
	for {
		if !a.syncNextRefund() {
			time.Sleep(time.Second)
		}
	}
}

func (a *app) syncNextRefund() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	var id string
	var version int64
	var attempt int
	err := a.db.QueryRowContext(ctx, `
		WITH next AS (
			SELECT stripe_refund FROM order_refunds
			WHERE sync_status IN ('queued','sending') AND next_at<=now()
			ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE order_refunds r SET attempts=r.attempts+1,sync_status='sending',next_at=now()+interval '45 seconds'
		FROM next WHERE r.stripe_refund=next.stripe_refund
		RETURNING r.stripe_refund,r.version,r.attempts`).Scan(&id, &version, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		log.Print("refund sync storage: ", err)
		return false
	}
	var p refundNotification
	var buyer order
	err = a.db.QueryRowContext(ctx, `
		SELECT o.id,coalesce(o.subscription_id,0),o.product_slug,o.stripe_payment,o.test_mode,o.source,o.email,o.device_id,coalesce(o.api_client_id,''),
		       r.stripe_refund,r.status,r.amount,upper(o.currency),r.version,r.updated_at
		FROM order_refunds r JOIN orders o ON o.id=r.order_id
		WHERE r.stripe_refund=$1 AND r.version=$2 AND NOT o.test_mode`, id, version).
		Scan(&p.Order.ID, &p.Order.SubscriptionID, &p.Order.ProductKey, &p.Order.TransactionID, &p.Order.TestMode,
			&buyer.Source, &buyer.Email, &buyer.Device, &buyer.APIClient,
			&p.Refund.ID, &p.Refund.Status, &p.Refund.Amount, &p.Refund.Currency, &p.Refund.Version, &p.Refund.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}
	result := "中台已确认"
	if err == nil {
		p.setBuyer(buyer)
		if buyer.APIClient != "" {
			err = a.sendPaymentAPIRefund(ctx, p, buyer.APIClient)
			result = "官网已确认退款状态"
		} else {
			err = a.sendRefundNotification(ctx, p)
		}
	}
	status := "processed"
	if err != nil {
		status, result = "queued", err.Error()
		if attempt >= 8 {
			status = "failed"
		}
	}
	saveCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	delay := 5 * (1 << min(attempt, 9))
	if _, err = a.db.ExecContext(saveCtx, `
		UPDATE order_refunds SET sync_status=$4,last_result=$5,next_at=now()+make_interval(secs => $6)
		WHERE stripe_refund=$1 AND version=$2 AND attempts=$3`, id, version, attempt, status, result, float64(delay)); err != nil {
		log.Print("record refund sync: ", err)
	}
	return true
}

func (p *refundNotification) setBuyer(o order) {
	p.Order.CheckoutSource = o.Source
	p.Order.BillingEmail = o.MiddlewareBillingEmail()
	p.Tracking.DeviceID = o.Device
}

func (a *app) sendRefundNotification(ctx context.Context, p refundNotification) error {
	base := normalOrigin(os.Getenv("GOPAY_V3_ORIGIN"))
	appID, secret := os.Getenv("GOPAY_V3_APP_ID"), os.Getenv("GOPAY_V3_TOKEN")
	if base == "" || appID == "" || secret == "" {
		return errors.New("中台 V3 地址或凭证未配置")
	}
	p.Event = "woocommerce_order_refunded"
	p.Site = catalogSite{Name: os.Getenv("GOPAY_SITE_NAME"), URL: a.base + "/"}
	if p.Site.Name == "" {
		p.Site.Name = "Buy vpn"
	}
	p.Refund.UpdatedAt = p.Refund.UpdatedAt.UTC()
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v3/application/woocommerce/order/refund", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-App-Id", appID)
	req.Header.Set("X-App-Token", secret)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("%s/refund/%s/%d", strings.TrimRight(a.base, "/"), p.Refund.ID, p.Refund.Version))
	resp, err := a.hc.Do(req)
	if err != nil {
		return errors.New("退款通知网络错误")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("退款通知 HTTP %d", resp.StatusCode)
	}
	var ack struct {
		Data struct {
			Processed bool `json:"processed"`
			Duplicate bool `json:"duplicate"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ack) != nil || (!ack.Data.Processed && !ack.Data.Duplicate) {
		return errors.New("中台未确认退款通知")
	}
	return nil
}
