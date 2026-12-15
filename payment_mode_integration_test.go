package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDukPayFormalURLValidation(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		want     bool
	}{
		{"https://payment.dukpay.com/public/merchant", true},
		{dukPayTestEndpoint, false},
		{"https://test.dukpay.com/public/merchant", false},
		{"https://payment.dukpay.com.invalid/public/merchant", false},
		{"https://other.example/public/merchant", false},
		{"https://user@payment.dukpay.com/public/merchant", false},
		{"https://payment.dukpay.com/public/merchant?override=1", false},
	} {
		if got := validDukPayLiveEndpoint(tc.endpoint); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.endpoint, got, tc.want)
		}
	}
}

func testPaymentAPIEnvironmentSwitch(t *testing.T, a *app) {
	t.Helper()
	t.Setenv("GOPAY_LIVE", "1")
	ctx := context.Background()
	if _, err := a.loadDukPayConfig(ctx, false, true); err == nil {
		t.Fatal("DukPay production silently fell back to sandbox")
	}
	for range 2 {
		if err := a.prepareDukPayLiveMerchantKey(ctx); err != nil {
			t.Fatal(err)
		}
	}
	views := a.dukPaySettingsViews(ctx)
	formal := views[1]
	if formal.MerchantPublic == "" || formal.Enabled || formal.Ready || !strings.HasSuffix(formal.WebhookURL, "/dukpay/webhook/live") {
		t.Fatal("preparing a merchant key did not leave live configuration disabled")
	}
	sandbox, err := a.loadDukPayConfig(ctx, true, true)
	if err != nil || sandbox.Live || sandbox.Endpoint != dukPayTestEndpoint {
		t.Fatal("sandbox lost its isolated configuration", err)
	}
	save := func(values url.Values) int {
		r := httptest.NewRequest(http.MethodPost, "/admin/payments", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		a.savePaymentSettings(w, r)
		return w.Code
	}
	if cfg, err := a.loadPaymentConfig(ctx); err != nil || cfg.APIMode != "test" {
		t.Fatal("existing API installs should default to sandbox", err)
	}
	body := paymentAPIRequest{RequestID: "env-switch-test-order", Product: "QA", ProductCode: "qa-environment", Email: "qa@example.com", Currency: "usd", Method: "stripe"}
	reserve := func(request paymentAPIRequest, test bool) order {
		t.Helper()
		var placed order
		w := httptest.NewRecorder()
		a.withStripe("api", func(snapshot *app, _ http.ResponseWriter, _ *http.Request) {
			if snapshot.isSandbox() != test || !strings.Contains(snapshot.stripeKey, "_"+modeForTest(test)+"_") {
				t.Fatal("API wrapper selected the wrong Stripe credentials")
			}
			placed, err = snapshot.reservePaymentAPI(ctx, "api-test-a", request, 100, "", 0)
			if err != nil {
				t.Fatal(err)
			}
		})(w, httptest.NewRequest(http.MethodPost, "/api/v1/payments/stripe", nil))
		if placed.ID == 0 {
			t.Fatalf("API order not reserved: %d", w.Code)
		}
		return placed
	}
	checkDirectMode := func() {
		for _, prefix := range []string{"", "/go-pay"} {
			site := *a
			site.prefix = prefix
			w := httptest.NewRecorder()
			site.withStripe("checkout", func(s *app, w http.ResponseWriter, r *http.Request) {
				if s.isSandbox() != (prefix != "") || !strings.Contains(s.stripeKey, "_"+modeForTest(prefix != "")+"_") {
					t.Fatal("wrong direct credentials", prefix)
				}
				w.WriteHeader(204)
			})(w, httptest.NewRequest("GET", prefix+"/checkout/?amount=4.99&currency=USD", nil))
			if w.Code != 204 {
				t.Fatal(w.Code)
			}
		}
	}
	checkDirectMode()
	first := reserve(body, true)
	if code := save(url.Values{"action": {"switch"}, "mode": {"live"}}); code != http.StatusSeeOther {
		t.Fatalf("switch to formal mode: %d", code)
	}
	checkDirectMode()
	retried := reserve(body, false)
	if first.ID != retried.ID || !retried.TestMode {
		t.Fatal("a sandbox retry created a formal order")
	}
	body.RequestID = "env-switch-live-order"
	live := reserve(body, false)
	if live.TestMode || live.ID == first.ID {
		t.Fatal("formal payment did not use the formal environment")
	}
	if code := save(url.Values{"action": {"switch"}, "mode": {"test"}}); code != http.StatusSeeOther {
		t.Fatalf("switch to sandbox: %d", code)
	}
	if retriedLive := reserve(body, true); retriedLive.TestMode || retriedLive.ID != live.ID {
		t.Fatal("formal retry migrated to sandbox")
	}
	if err = a.applyDukPayStatus(ctx, dukPayOrderData{BusinessNo: "absent-payment-mode-test", OrderNo: "fake", Status: "success"}, false); err == nil {
		t.Fatal("unknown DukPay notification should be rejected")
	}
	if _, err = a.loadDukPayConfig(ctx, false, true); err == nil || errors.Is(err, context.Canceled) {
		t.Fatal("switching Stripe turned on unconfigured formal DukPay", err)
	}
}
