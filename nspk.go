package main

import (
	"bytes"
	"context"
	"crypto/md5" // Provider-defined signature algorithm; not a password hash.
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const nspkBase = "https://business.cixsdpxj.info"

func nspkKey() string { return strings.TrimSpace(os.Getenv("GOPAY_NSPK_KEY")) }
func (a *app) nspkReady() bool {
	return a.prefix == "" && !a.isSandbox() && nspkKey() != "" && os.Getenv("GOPAY_NSPK_ENABLED") == "1"
}

type nspkPayment struct {
	Token, Status, Currency string
	Amount                  json.Number
	OrderNumber             string `json:"order_number"`
	Extra                   string `json:"extra_return_param"`
}
type nspkResponse struct {
	Success       bool
	Token         string
	ProcessingURL []map[string]string `json:"processingUrl"`
	Payment       nspkPayment
	Link          struct{ URL string }
}

// The bearer key is sent only to the fixed API origin. Provider errors are
// deliberately summarized so payment URLs and credentials never reach logs.
func (a *app) nspkAPI(ctx context.Context, method, path string, payload any, dest any) error {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, nspkBase+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+nspkKey())
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return errors.New("QR NSPK network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("QR NSPK HTTP %d", resp.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(dest); err != nil {
		return errors.New("invalid QR NSPK response")
	}
	return nil
}

func nspkURL(raw string, apiOnly bool) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "443") && (!apiOnly || u.Hostname() == "business.cixsdpxj.info")
}

func (a *app) openNSPK(ctx context.Context, o order, r *http.Request) (string, error) {
	if o.TestMode || o.Period != "" || a.prefix != "" {
		return "", errors.New("QR NSPK requires a live one-time order")
	}
	// Reserve once, before any external request. An ambiguous network failure
	// must never silently create a second payment on a button retry.
	result, err := a.db.ExecContext(ctx, "INSERT INTO nspk_payments(order_id) VALUES($1) ON CONFLICT DO NOTHING", o.ID)
	if err != nil {
		return "", err
	}
	inserted, _ := result.RowsAffected()
	var providerToken sql.NullString
	var paymentURL string
	var processing string
	if err = a.db.QueryRowContext(ctx, "SELECT token,payment_url,processing_url FROM nspk_payments WHERE order_id=$1", o.ID).Scan(&providerToken, &paymentURL, &processing); err != nil {
		return "", err
	}
	if paymentURL != "" && nspkURL(paymentURL, false) {
		return paymentURL, nil
	}
	var response nspkResponse
	if inserted == 1 {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		// Only the loopback reverse proxy may supply this header. Nginx
		// overwrites X-Real-IP with its observed client address.
		if peer := net.ParseIP(ip); peer != nil && peer.IsLoopback() {
			if clientIP := net.ParseIP(r.Header.Get("X-Real-IP")); clientIP != nil {
				ip = clientIP.String()
			}
		}
		if net.ParseIP(ip) == nil {
			ip = "127.0.0.1"
		}
		email := o.Email
		if email == "" {
			email = o.MiddlewareBillingEmail()
		}
		payload := map[string]any{
			"product": o.Name, "amount": o.Amount, "currency": strings.ToUpper(o.Currency),
			"orderNumber": strconv.FormatInt(o.ID, 10), "extraReturnParam": "gopay:" + strconv.FormatInt(o.ID, 10),
			"callbackUrl": a.base + "/nspk/webhook", "redirectSuccessUrl": a.base + "/nspk/return?key=" + url.QueryEscape(o.Key),
			"redirectFailUrl": a.base + "/nspk/return?key=" + url.QueryEscape(o.Key), "locale": "en",
			"bank_account": map[string]string{"requisite_type": "link"}, "customer": map[string]string{"email": email, "ip": ip},
		}
		err = a.nspkAPI(ctx, "POST", "/api/v1/payments", payload, &response)
		if err == nil && (!response.Success || response.Token == "" || len(response.Token) > 255) {
			err = errors.New("QR NSPK did not initialize payment")
		}
		if err != nil {
			a.db.ExecContext(ctx, "UPDATE nspk_payments SET state='unknown',last_result=$2,updated_at=now() WHERE order_id=$1", o.ID, err.Error())
			return "", err
		}
		providerToken = sql.NullString{String: response.Token, Valid: true}
		for _, p := range response.ProcessingURL {
			if p["trader"] != "" {
				processing = p["trader"]
				break
			}
		}
		if _, err = a.db.ExecContext(ctx, "UPDATE nspk_payments SET token=$2,processing_url=$3,state='init',next_check=now()+interval '30 seconds',updated_at=now() WHERE order_id=$1", o.ID, response.Token, processing); err != nil {
			return "", err
		}
	} else {
		// The initialization reply was lost or is still being processed. A new
		// create request is unsafe because this API documents no idempotency key.
		if !providerToken.Valid {
			return "", errors.New("QR NSPK initialization pending; do not create another payment")
		}
	}
	if !nspkURL(processing, true) {
		return "", errors.New("unexpected QR NSPK processing URL")
	}
	// Resolve the provider's link without forwarding our merchant bearer key.
	req, err := http.NewRequestWithContext(ctx, "GET", processing, nil)
	if err != nil {
		return "", err
	}
	client := *publicCallbackClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !nspkURL(req.URL.String(), false) {
			return errors.New("unexpected QR NSPK redirect")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("QR NSPK payment link network error")
	}
	defer resp.Body.Close()
	var resolved nspkResponse
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&resolved) != nil || !resolved.Success || !nspkURL(resolved.Link.URL, false) {
		return "", errors.New("QR NSPK bank payment link unavailable")
	}
	if _, err = a.db.ExecContext(ctx, "UPDATE nspk_payments SET payment_url=$2,state='pending',updated_at=now() WHERE order_id=$1", o.ID, resolved.Link.URL); err != nil {
		return "", err
	}
	return resolved.Link.URL, nil
}

type nspkNotification struct {
	Token, Type, Status, ExtraReturnParam, OrderNumber, Currency, GatewayCurrency, Signature string
	Amount, GatewayAmount                                                                    json.Number
}

func validNSPKSignature(n nspkNotification, key string) bool {
	if key == "" {
		return false
	}
	values := []string{n.Token, n.Type, n.Status, n.ExtraReturnParam, n.OrderNumber, n.Amount.String(), n.Currency, n.GatewayAmount.String(), n.GatewayCurrency}
	var b strings.Builder
	for _, v := range values {
		b.WriteString(strconv.Itoa(utf8.RuneCountInString(v)))
		b.WriteString(v)
	}
	b.WriteString(key)
	sum := md5.Sum([]byte(b.String()))
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(n.Signature)), []byte(hex.EncodeToString(sum[:]))) == 1
}

func (a *app) confirmNSPK(ctx context.Context, providerToken string) error {
	if providerToken == "" || nspkKey() == "" || a.prefix != "" {
		return errors.New("QR NSPK unavailable")
	}
	var id int64
	if err := a.db.QueryRowContext(ctx, "SELECT order_id FROM nspk_payments WHERE token=$1", providerToken).Scan(&id); err != nil {
		return err
	}
	var response nspkResponse
	if err := a.nspkAPI(ctx, "GET", "/api/v1/payments/"+url.PathEscape(providerToken), nil, &response); err != nil {
		return err
	}
	if !response.Success {
		return errors.New("QR NSPK status query unsuccessful")
	}
	return a.applyNSPK(ctx, id, providerToken, response.Payment)
}

func (a *app) applyNSPK(ctx context.Context, id int64, providerToken string, payment nspkPayment) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	o, err := scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND NOT legacy FOR UPDATE", id))
	if err != nil {
		return err
	}
	amount, err := payment.Amount.Int64()
	if err != nil || o.TestMode || o.Period != "" || o.Method != "nspk" || payment.Token != providerToken || payment.OrderNumber != strconv.FormatInt(id, 10) || payment.Extra != "gopay:"+strconv.FormatInt(id, 10) || amount != o.Amount || strings.ToLower(payment.Currency) != o.Currency {
		return errors.New("QR NSPK payment does not match order")
	}
	state := payment.Status
	switch state {
	case "init", "pending", "approved", "declined", "expired":
	default:
		return errors.New("unknown QR NSPK payment status")
	}
	if o.Status == "completed" {
		return nil
	}
	if _, err = tx.ExecContext(ctx, "UPDATE nspk_payments SET state=$2,last_result=$3,updated_at=now(),next_check=now()+interval '30 seconds' WHERE order_id=$1 AND token=$4", id, state, "provider status: "+state, providerToken); err != nil {
		return err
	}
	if state == "approved" {
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET status='completed',gateway_reference=$2,paid_at=now() WHERE id=$1", id, "nspk_"+providerToken); err != nil {
			return err
		}
		if err = enqueueDeliveries(ctx, tx, o); err != nil {
			return err
		}
	} else if state == "declined" || state == "expired" {
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET status='failed' WHERE id=$1 AND status='pending'", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (a *app) nspkWebhook(w http.ResponseWriter, r *http.Request) {
	if a.prefix != "" || nspkKey() == "" {
		http.NotFound(w, r)
		return
	}
	var n nspkNotification
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&n) != nil || n.Type != "pay" || !validNSPKSignature(n, nspkKey()) {
		http.Error(w, "Invalid notification", 400)
		return
	}
	// Never trust a browser redirect or an unauthenticated paid status. Verify
	// the signed notification again through the authenticated status API.
	if err := a.confirmNSPK(r.Context(), n.Token); err != nil {
		http.Error(w, "Retry notification", 503)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (a *app) nspkReturn(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if a.prefix != "" || !keyRE.MatchString(key) {
		http.NotFound(w, r)
		return
	}
	var providerToken sql.NullString
	err := a.db.QueryRowContext(r.Context(), "SELECT n.token FROM nspk_payments n JOIN orders o ON o.id=n.order_id WHERE o.checkout_key=$1 AND NOT o.test_mode AND NOT o.legacy", key).Scan(&providerToken)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if providerToken.Valid {
		_ = a.confirmNSPK(r.Context(), providerToken.String)
	}
	// Pending payments retain a pending page; this redirect cannot grant access.
	http.Redirect(w, r, a.receiptURL(key), http.StatusSeeOther)
}

func (a *app) runNSPKChecks() {
	if a.prefix != "" {
		return
	}
	for {
		if nspkKey() != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
			var providerToken string
			err := a.db.QueryRowContext(ctx, `WITH next AS (SELECT n.order_id FROM nspk_payments n JOIN orders o ON o.id=n.order_id WHERE n.token IS NOT NULL AND n.state IN ('init','pending') AND n.next_check<=now() AND o.status='pending' AND o.created_at>now()-interval '7 days' ORDER BY n.next_check LIMIT 1 FOR UPDATE OF n SKIP LOCKED) UPDATE nspk_payments n SET next_check=now()+interval '30 seconds' FROM next WHERE n.order_id=next.order_id RETURNING n.token`).Scan(&providerToken)
			if err == nil {
				if e := a.confirmNSPK(ctx, providerToken); e != nil {
					a.db.ExecContext(ctx, "UPDATE nspk_payments SET last_result='status verification failed',updated_at=now() WHERE token=$1", providerToken)
				}
			}
			cancel()
		}
		time.Sleep(3 * time.Second)
	}
}
