package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Run only against a dedicated disposable database, never the payment database.
func TestSandboxPolicyDatabaseLifecycle(t *testing.T) {
	dsn := os.Getenv("GOPAY_POLICY_TEST_DB")
	if dsn == "" {
		t.Skip("dedicated policy test database not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil || !strings.HasPrefix(u.Path, "/gopay_policy_test_") {
		t.Fatal("requires disposable policy test database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	for range 2 {
		if _, err = db.ExecContext(ctx, schema); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPAY_SETTINGS_KEY", strings.Repeat("01", 32))
	t.Setenv("GOPAY_V3_ORIGIN", "https://middleware.invalid")
	t.Setenv("GOPAY_V3_APP_ID", "policy-test")
	t.Setenv("GOPAY_V3_TOKEN", "policy-test-token")
	a := app{db: db, base: "https://buy.freevpn.fyi", stripeKey: "sk_test_" + strings.Repeat("x", 24), stripeSecret: "whsec_policy_test", tmpl: newTemplates()}
	a.hc = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"data":{"processed":true}}`
		if r.URL.Host == "api.stripe.com" {
			if strings.Contains(r.URL.Path, "checkout/sessions") {
				body = `{"id":"cs_test_` + token() + `","url":"https://checkout.stripe.com/c/pay/test"}`
			} else {
				body = `{"id":"sub_policy_test","status":"active","customer":"cus_policy_test","current_period_end":1800000000}`
			}
		} else {
			var p subscriptionSyncPayload
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Error(err)
			}
			if !p.TestMode || !p.AllowTestEntitlements {
				t.Error("subscription status lost initial test policy")
			}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	if err = a.seedPaymentSettings(ctx); err != nil {
		t.Fatal(err)
	}
	cfg, err := a.loadPaymentConfig(ctx)
	if err != nil || cfg.AllowTestEntitlements {
		t.Fatal("new policy must default off", err)
	}
	if _, err = db.Exec(`INSERT INTO products(slug,name,currency,amount) VALUES('policy-test','Policy test','usd',699); INSERT INTO plans(product_id,scheme,period,interval_count,amount) SELECT id,'month-policy','month',1,699 FROM products WHERE slug='policy-test'`); err != nil {
		t.Fatal(err)
	}
	setPolicy := func(value string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/admin/payments", strings.NewReader(url.Values{"action": {"test_entitlements"}, "allow_test_entitlements": {value}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		a.savePaymentSettings(w, r)
		if w.Code != 303 {
			t.Fatalf("save policy: %d %s", w.Code, w.Body.String())
		}
	}
	createOrder := func(subscribe string) order {
		t.Helper()
		key := token()
		form := url.Values{"product": {"policy-test"}, "source": {"web"}, "email": {"policy@example.com"}, "key": {key}, "subscribe": {subscribe}}
		r := httptest.NewRequest("POST", "/api/payment", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", a.base)
		w := httptest.NewRecorder()
		a.withStripe("start", (*app).startPayment)(w, r)
		if w.Code != 200 {
			t.Fatalf("start payment: %d %s", w.Code, w.Body.String())
		}
		o, e := scanOrder(db.QueryRow("SELECT "+orderFields+" FROM orders WHERE checkout_key=$1", key))
		if e != nil {
			t.Fatal(e)
		}
		return o
	}
	off := createOrder("0")
	if off.AllowTestEntitlements {
		t.Fatal("off policy enabled on order")
	}
	setPolicy("1")
	enabled := createOrder("1")
	if !enabled.allowsTestEntitlements() {
		t.Fatal("enabled policy not persisted")
	}
	setPolicy("0")
	after := createOrder("0")
	if after.AllowTestEntitlements {
		t.Fatal("disabled policy not persisted")
	}
	old, err := scanOrder(db.QueryRow("SELECT "+orderFields+" FROM orders WHERE id=$1", enabled.ID))
	if err != nil || !old.allowsTestEntitlements() {
		t.Fatal("switch rewrote existing order", err)
	}
	inv := stripeInvoice{ID: "in_policy_first", Subscription: "sub_policy_test", Customer: "cus_policy_test", Currency: "usd", Status: "paid", BillingReason: "subscription_create", AmountPaid: 699, PaymentIntent: "pi_policy_first"}
	inv.SubscriptionDetails.Metadata = map[string]string{"gopay_order": strconv.FormatInt(enabled.ID, 10)}
	if err = a.finishInvoice(ctx, inv); err != nil {
		t.Fatal(err)
	}
	inv.ID = "in_policy_renewal"
	inv.PaymentIntent = "pi_policy_renewal"
	inv.BillingReason = "subscription_cycle"
	if err = a.finishInvoice(ctx, inv); err != nil {
		t.Fatal(err)
	}
	renewal, err := scanOrder(db.QueryRow("SELECT "+orderFields+" FROM orders WHERE stripe_invoice=$1", inv.ID))
	if err != nil || !renewal.Renewal || !renewal.allowsTestEntitlements() {
		t.Fatal("renewal lost initial policy", err)
	}
	if _, err = db.Exec("UPDATE subscriptions SET cancel_at_period_end=true WHERE id=$1", renewal.SubscriptionID); err != nil {
		t.Fatal(err)
	}
	if _, err = a.sendSubscriptionStatus(ctx, renewal.SubscriptionID, 1); err != nil {
		t.Fatal(err)
	}
	// The isolated transport above only uses fake provider responses.
	t.Setenv("GOPAY_LIVE", "1")
	// Formal checkout must ignore the enabled global test policy.
	setPolicy("1")
	if _, err = db.Exec("UPDATE payment_settings SET mode='live'"); err != nil {
		t.Fatal(err)
	}
	key, err := sealSetting("sk_live_"+strings.Repeat("x", 24), "live:key")
	if err != nil {
		t.Fatal(err)
	}
	wh, err := sealSetting("whsec_policy_live", "live:webhook")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO stripe_credentials(mode,secret_key,webhook_secret) VALUES('live',$1,$2)", key, wh); err != nil {
		t.Fatal(err)
	}
	live := createOrder("0")
	if live.TestMode || live.AllowTestEntitlements {
		t.Fatal("live order inherited test policy")
	}
	// Historical App purchases opened with source=web contain only the device email.
	if _, err = db.Exec("UPDATE orders SET email='device-policy-test@apple.com' WHERE id=$1", enabled.ID); err != nil {
		t.Fatal(err)
	}
	var cancelRequest subscriptionCancelRequest
	cancelRequest.RequestID = "policy-device-cancel"
	cancelRequest.User.DeviceID = "device-policy-test"
	resolved, err := a.resolveCancellationSubscription(ctx, cancelRequest, true)
	if err != nil || resolved != renewal.SubscriptionID {
		t.Fatalf("device-email subscription lookup: %d %v", resolved, err)
	}
	var owns bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM subscriptions s WHERE s.id=$1"+subscriptionBuyerMatch+")", resolved, "", "", "device-policy-test").Scan(&owns); err != nil || !owns {
		t.Fatal("explicit subscription ownership must use the same device-email match", err)
	}
	// A different device, conflicting stored device, and other environment must not match.
	for _, device := range []string{"unrelated-device", "device-policy-test"} {
		cancelRequest.RequestID = token()
		cancelRequest.User.DeviceID = device
		_, err = a.resolveCancellationSubscription(ctx, cancelRequest, device != "device-policy-test")
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unexpected cross-buyer or cross-mode match: %v", err)
		}
	}
	if _, err = db.Exec("UPDATE orders SET device_id='another-stored-device' WHERE id=$1", enabled.ID); err != nil {
		t.Fatal(err)
	}
	cancelRequest.RequestID = token()
	cancelRequest.User.DeviceID = "device-policy-test"
	if _, err = a.resolveCancellationSubscription(ctx, cancelRequest, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("email fallback overrode an explicit conflicting device", err)
	}
	if _, err = db.Exec("UPDATE orders SET device_id='' WHERE id=$1;", enabled.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO subscriptions(initial_order_id,stripe_id,status) VALUES($1,'sub_policy_duplicate','active')", enabled.ID); err != nil {
		t.Fatal(err)
	}
	cancelRequest.RequestID = token()
	if _, err = a.resolveCancellationSubscription(ctx, cancelRequest, true); !errors.Is(err, errAmbiguousSubscription) {
		t.Fatal("multiple subscriptions must not silently select or cancel one", err)
	}
	// Check the changed admin order scans and templates against real PostgreSQL.
	for _, view := range []string{"orders", "payment_logs", "payments", "products"} {
		w := httptest.NewRecorder()
		a.dashboard(w, httptest.NewRequest("GET", "/admin/?view="+view, nil))
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Fatalf("admin %s: %d %s", view, w.Code, w.Body.String())
		}
	}
	testBatchCancellationAndPurchaseRules(t, &a)
	testNSPKDatabaseLifecycle(t, &a)
	testPaymentAPIDatabaseLifecycle(t, &a)
	testDukPayDatabaseLifecycle(t, &a)
	testPaymentAPIEnvironmentSwitch(t, &a)
}
