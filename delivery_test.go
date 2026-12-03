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
				TestMode bool `json:"test_mode"`
			} `json:"order"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode push payload: %v", err)
		} else if !payload.Order.TestMode {
			t.Error("sandbox push did not mark the order as a test")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"processed":true,"local_order_id":742}}`))
	}))
	defer server.Close()
	t.Setenv("GOPAY_V3_ORIGIN", server.URL)

	app := &app{base: "https://buy.freevpn.fyi", hc: server.Client()}
	order := order{
		ID: 42, Slug: "sandbox-connectivity-test", Name: "Sandbox connectivity test",
		Amount: 299, Currency: "usd", Source: "web", Email: "sandbox-test@example.com",
		Payment: "pi_sandbox_connectivity_test", TestMode: true,
		PaidAt: sql.NullTime{Time: time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC), Valid: true},
	}
	result, err := app.sendPaid(context.Background(), order, "middleware")
	if err != nil {
		t.Fatalf("send sandbox paid order: %v", err)
	}
	if result != "confirmed, middleware order 742" {
		t.Fatalf("got result %q", result)
	}
}
