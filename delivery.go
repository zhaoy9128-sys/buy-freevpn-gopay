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
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var currencyRE = regexp.MustCompile("^(usd|eur|cny|gbp|cad|aud|hkd|sgd)$")

func enqueueDeliveries(ctx context.Context, tx *sql.Tx, o order) error {
	if o.APIClient != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO payment_api_deliveries(order_id) SELECT $1 FROM payment_api_clients WHERE id=$2 AND (CASE WHEN $3 THEN test_callback ELSE callback END)<>'' ON CONFLICT DO NOTHING`, o.ID, o.APIClient, o.TestMode); err != nil {
			return err
		}
		// DukPay API orders retain their client callback and also use the legacy
		// V3 middleware delivery, matching browser-created Stripe/DukPay orders.
		// Other API providers keep the client-callback-only behavior.
		if o.Method != "dukpay" {
			return nil
		}
	}
	if o.Source == "app" && o.Device != "" {
		_, err := tx.ExecContext(ctx, "INSERT INTO device_accounts(device_id) SELECT $1 FROM orders WHERE id=$2 AND NOT test_mode ON CONFLICT DO NOTHING", o.Device, o.ID)
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO deliveries(order_id,destination,status) SELECT id,'middleware','queued' FROM orders WHERE id=$1 ON CONFLICT DO NOTHING", o.ID); err != nil {
		return err
	}
	if o.Source == "web" && o.Origin != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO deliveries(order_id,destination,status) SELECT id,'website',CASE WHEN test_mode THEN 'sandbox' ELSE 'queued' END FROM orders WHERE id=$1 ON CONFLICT DO NOTHING", o.ID); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) runDeliveries() {
	for range 3 {
		go func() {
			for {
				if !a.deliverNext() {
					time.Sleep(time.Second)
				}
			}
		}()
	}
}

func (a *app) deliverNext() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	var id int64
	var attempt int
	var destination string
	err := a.db.QueryRowContext(ctx, "WITH next AS (SELECT d.order_id,d.destination FROM deliveries d JOIN orders o ON o.id=d.order_id WHERE (d.destination='middleware' OR NOT o.test_mode) AND NOT o.legacy AND d.status IN ('queued','sending') AND d.next_at<=now() ORDER BY d.next_at LIMIT 1 FOR UPDATE OF d SKIP LOCKED) UPDATE deliveries d SET attempts=d.attempts+1,status='sending',next_at=now()+interval '45 seconds' FROM next n WHERE d.order_id=n.order_id AND d.destination=n.destination RETURNING d.order_id,d.destination,d.attempts").Scan(&id, &destination, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		log.Print("delivery storage: ", err)
		return false
	}
	o, err := scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND NOT legacy AND status='completed'", id))
	result := ""
	if err == nil {
		result, err = a.sendPaid(ctx, o, destination)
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
	if _, err = a.db.ExecContext(saveCtx, "UPDATE deliveries SET status=$4,last_result=$5,next_at=now()+make_interval(secs => $6) WHERE order_id=$1 AND destination=$2 AND attempts=$3", id, destination, attempt, status, result, float64(delay)); err != nil {
		log.Print("record delivery result: ", err)
	}
	return true
}

// The per-order policy stays fixed across retries, renewals and cancellation.
// Test payments remain labelled as tests even when test access is requested.
func (o order) allowsTestEntitlements() bool {
	return o.TestMode && !o.Legacy && o.AllowTestEntitlements
}

func (o order) MiddlewareBillingEmail() string {
	if o.Source == "app" {
		return o.Device + "@apple.com"
	}
	return o.Email
}

func (a *app) sendPaid(ctx context.Context, o order, dest string) (string, error) {
	var target string
	headers := http.Header{"Content-Type": {"application/json"}}
	t := o.PaidAt.Time
	paid := t.UTC().Format("2006-01-02 15:04:05")
	mode := "one_time"
	billing := "One-time payment"
	sub := o.Period != ""
	if sub {
		mode = "subscription"
		billing = fmt.Sprintf("Every %d %s", o.Interval, o.Period)
		if o.Interval > 1 {
			billing += "s"
		}
	}
	num := strconv.FormatInt(o.ID, 10)
	total := fmt.Sprintf("%d.%02d", o.Amount/100, o.Amount%100)
	items := map[string]any{"product_slug": o.Slug, "variation_slug": "", "quantity": 1, "total": total}
	ord := map[string]any{"order_id": o.ID, "order_number": num, "status": "completed", "currency": strings.ToUpper(o.Currency), "total": total, "transaction_id": o.Payment, "purchase_type": mode, "is_subscription": sub, "is_renewal": o.Renewal, "subscription_id": o.SubscriptionID, "date_paid": paid}
	ord["test_mode"] = o.TestMode
	if sub && o.RecurringAmount > 0 {
		ord["recurring_total"] = fmt.Sprintf("%d.%02d", o.RecurringAmount/100, o.RecurringAmount%100)
		if !o.Renewal && o.FirstDiscount > 0 {
			savings := o.RecurringAmount - o.Amount
			ord["first_discount_percent"], ord["discount_total"] = o.FirstDiscount, fmt.Sprintf("%d.%02d", savings/100, savings%100)
		}
	}
	payload := map[string]any{"event": "woocommerce_order_paid", "order": ord, "items": []any{items}}
	client := a.hc
	if dest == "website" {
		var secret string
		if err := a.db.QueryRowContext(ctx, "SELECT callback,token FROM websites WHERE origin=$1", o.Origin).Scan(&target, &secret); err != nil || target == "" || secret == "" {
			return "", errors.New("website callback or token is missing")
		}
		key := a.base + "/#order-" + num
		headers.Set("Authorization", "Bearer "+secret)
		headers.Set("X-GoxVPN-Idempotency-Key", key)
		payload["idempotency_key"], payload["site_url"], payload["checkout_id"], payload["return_origin"] = key, a.base+"/", o.ExternalID, o.Origin
		payload["user"] = map[string]any{"userid": o.UserID, "email": o.Email, "needs_registration": o.UserID == ""}
		client = publicCallbackClient
	} else {
		base := normalOrigin(os.Getenv("GOPAY_V3_ORIGIN"))
		id, secret := os.Getenv("GOPAY_V3_APP_ID"), os.Getenv("GOPAY_V3_TOKEN")
		if base == "" || id == "" || secret == "" {
			return "", errors.New("middleware endpoint or credentials are missing")
		}
		target = base + "/api/v3/application/woocommerce/order/paid"
		headers.Set("X-App-Id", id)
		headers.Set("X-App-Token", secret)
		ord["allow_test_entitlements"] = o.allowsTestEntitlements()
		ord["product_mapping"], ord["checkout_source"], ord["billing_email"] = "product_slug", o.Source, o.MiddlewareBillingEmail()
		ord["payment_method"], ord["payment_method_title"], ord["customer_id"] = o.Method, adminMethodLabel(o.Method), 0
		items["product_key"], items["product_id"], items["variation_id"], items["name"], items["sku"] = o.Slug, o.ProductID, 0, o.Name, o.ProductCode
		items["purchase_type"], items["is_subscription"], items["billing"], items["billing_period"], items["billing_interval"], items["scheme_id"] = mode, sub, billing, o.Period, o.Interval, o.Scheme
		payload["time"], payload["trigger"] = paid, "completed"
		siteName := os.Getenv("GOPAY_SITE_NAME")
		if siteName == "" {
			siteName = "Buy vpn"
		}
		payload["site"] = map[string]string{"name": siteName, "url": a.base + "/"}
		payload["tracking"] = map[string]string{"custom_tg_id": "", "device_id": o.Device, "middleware_user_id": o.UserID, "userid": o.UserID, "_vpn_sync_done": "no"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header = headers
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("notification network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		message := strings.TrimSpace(string(body))
		if message == "" {
			return "", fmt.Errorf("notification HTTP %d", resp.StatusCode)
		}
		return "", fmt.Errorf("notification HTTP %d: %s", resp.StatusCode, message)
	}
	var ack struct {
		Success bool
		Data    struct {
			Processed    bool `json:"processed"`
			Duplicate    bool `json:"duplicate"`
			LocalOrderID any  `json:"local_order_id"`
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ack) != nil {
		return "", errors.New("invalid confirmation response")
	}
	if dest == "website" && ack.Success {
		return "confirmed", nil
	}
	if dest == "middleware" && (ack.Data.Processed || ack.Data.Duplicate) {
		if ack.Data.LocalOrderID == nil {
			return "confirmed by middleware", nil
		}
		return fmt.Sprintf("confirmed, middleware order %v", ack.Data.LocalOrderID), nil
	}
	return "", errors.New("receiver did not confirm payment")
}

var blockedPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, block := range blockedPublic {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

var publicCallbackClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		TLSHandshakeTimeout: 4 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || port != "443" {
				return nil, errors.New("unexpected callback port")
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, errors.New("callback has no address")
			}
			for _, ip := range ips {
				if !publicAddress(ip) {
					return nil, errors.New("callback has a non-public address")
				}
			}
			dial := net.Dialer{Timeout: 3 * time.Second}
			for _, ip := range ips {
				conn, e := dial.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if e == nil {
					return conn, nil
				}
				err = e
			}
			return nil, err
		},
	},
}

func callbackURLValid(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "443")
}
