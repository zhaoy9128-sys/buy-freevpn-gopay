package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSandboxMiddlewarePushUsesV3AuthAndTestFlag(t *testing.T) {
	t.Setenv("GOPAY_V3_ORIGIN", "https://test.invalid")
	t.Setenv("GOPAY_V3_APP_ID", "test-app")
	t.Setenv("GOPAY_V3_TOKEN", "test-token")

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v3/application/woocommerce/order/paid" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-App-Id") != "test-app" || r.Header.Get("X-App-Token") != "test-token" {
			t.Error("V3 authentication headers were not sent")
		}
		var payload struct {
			Order struct {
				TestMode      bool   `json:"test_mode"`
				Currency      string `json:"currency"`
				Total         string `json:"total"`
				PaymentMethod string `json:"payment_method"`
			} `json:"order"`
			Items []struct {
				ProductID  int64  `json:"product_id"`
				ProductKey string `json:"product_key"`
			} `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode push payload: %v", err)
		} else {
			if !payload.Order.TestMode || payload.Order.Currency != "RUB" || payload.Order.Total != "578.73" || payload.Order.PaymentMethod != "dukpay" {
				t.Errorf("V3 push did not preserve the sandbox DukPay payment: %+v", payload.Order)
			}
			if len(payload.Items) != 1 || payload.Items[0].ProductID != 42 || payload.Items[0].ProductKey != "nexrayvpn-vip-month" {
				t.Errorf("V3 push did not preserve catalog mapping: %+v", payload.Items)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"processed":true}}`))
	}))
	defer server.Close()
	t.Setenv("GOPAY_V3_ORIGIN", server.URL)

	app := &app{base: "https://buy.freevpn.fyi", hc: server.Client()}
	order := order{
		ID: 100, ProductID: 42, Slug: "nexrayvpn-vip-month", Name: "NexrayVPN VIP Month",
		Amount: 57873, Currency: "rub", Source: "web", Email: "sandbox-test@example.com",
		Payment: "dukpay_sandbox_connectivity_test", Method: "dukpay", TestMode: true,
		PaidAt: sql.NullTime{Time: time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC), Valid: true},
	}
	result, err := app.sendPaid(context.Background(), order, "middleware")
	if err != nil {
		t.Fatalf("send sandbox paid order: %v", err)
	}
	if result != "confirmed by middleware" {
		t.Fatalf("got result %q", result)
	}
}

func TestPaidTestEntitlementPolicy(t *testing.T) {
	t.Setenv("GOPAY_V3_APP_ID", "test-app")
	t.Setenv("GOPAY_V3_TOKEN", "test-token")
	for _, tc := range []struct {
		name                                 string
		test, enabled, legacy, renewal, want bool
	}{
		{name: "disabled sandbox", test: true},
		{name: "enabled sandbox", test: true, enabled: true, want: true},
		{name: "sandbox renewal", test: true, enabled: true, renewal: true, want: true},
		{name: "live cannot request test rights", enabled: true},
		{name: "legacy cannot request test rights", test: true, enabled: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p struct {
					Order struct {
						Test    bool  `json:"test_mode"`
						Allow   *bool `json:"allow_test_entitlements"`
						Renewal bool  `json:"is_renewal"`
					} `json:"order"`
				}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Error(err)
					return
				}
				if p.Order.Allow == nil || *p.Order.Allow != tc.want || p.Order.Test != tc.test || p.Order.Renewal != tc.renewal {
					t.Errorf("incorrect test policy: %+v", p.Order)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"processed":true}}`))
			}))
			defer server.Close()
			t.Setenv("GOPAY_V3_ORIGIN", server.URL)
			a := app{base: "https://buy.freevpn.fyi", hc: server.Client()}
			o := order{ID: 42, Amount: 699, Currency: "usd", Source: "web", TestMode: tc.test, AllowTestEntitlements: tc.enabled, Legacy: tc.legacy, Renewal: tc.renewal, Period: "month"}
			if _, err := a.sendPaid(context.Background(), o, "middleware"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
