package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRefundLinkRequiresLoginAndSameOriginSubmission(t *testing.T) {
	a := &app{base: "https://buy.freevpn.fyi"}
	handler := a.admin(func(http.ResponseWriter, *http.Request) {
		t.Fatal("refund handler reached without an admin session")
	})
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/admin/refund?order_id=123", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/login?refund_order=123" {
		t.Fatalf("unexpected refund login redirect: %d %q", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/admin/?view=refunds", nil))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/login?support=1" {
		t.Fatalf("unexpected after-sales login redirect: %d %q", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/admin/refund", nil)
	r.Header.Set("Origin", "https://example.com")
	handler(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin submission returned %d", w.Code)
	}
}

func TestAfterSalesListSeparatesRefundAndSubscriptionActions(t *testing.T) {
	var out bytes.Buffer
	data := map[string]any{
		"View": "refunds", "Return": "/admin/?view=refunds",
		"Pager": pagination{Page: 1, Pages: 1, Size: 10},
		"Orders": []order{
			{ID: 41, Status: "completed", Payment: "pi_one", Source: "web", Email: "buyer@example.com"},
			{ID: 42, Status: "completed", Payment: "pi_sub", Source: "app", Device: "test-device", Period: "month", SubscriptionID: 81},
			{ID: 43, Status: "completed", Payment: "pi_unlinked", Period: "week"},
		},
	}
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, expected := range []string{"buyer@example.com", "test-device@apple.com", "设备 ID test-device", "order_id=41", "q=subscription%3A81", "订阅记录待关联"} {
		if !strings.Contains(html, expected) {
			t.Errorf("after-sales list missing %q", expected)
		}
	}
	if strings.Contains(html, "order_id=42") || strings.Contains(html, "order_id=43") {
		t.Fatal("subscription received a refund link")
	}
}

func TestRefundPageShowsConfirmationAndDeliveryStatus(t *testing.T) {
	var out bytes.Buffer
	err := newTemplates().ExecuteTemplate(&out, "admin", map[string]any{
		"View": "refund", "Order": order{ID: 42, Amount: 699, Currency: "usd", TestMode: true},
		"Remaining": int64(400), "RequestKey": strings.Repeat("a", 48),
		"Refunds": []refundRow{{ID: "re_example", Status: "succeeded", Amount: 299, SyncStatus: "failed"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`name="amount_minor" value="400"`, "Stripe 沙盒", "退款成功", "重试通知"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("refund page missing %q", want)
		}
	}
}

type refundTestTransport func(*http.Request) (*http.Response, error)

func (f refundTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCreateRefundSendsFixedAmountAndIdempotencyKey(t *testing.T) {
	a := &app{hc: &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://api.stripe.com/v1/refunds" {
			t.Errorf("unexpected Stripe request %s %s", r.Method, r.URL)
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("payment_intent") != "pi_example" || r.PostForm.Get("amount") != "400" {
			t.Errorf("unexpected refund form %v: %v", r.PostForm, err)
		}
		if r.Header.Get("Idempotency-Key") != "gopay-refund-42-test" {
			t.Error("refund request has the wrong idempotency key")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"re_example","amount":400,"status":"pending"}`))}, nil
	})}}
	got, err := a.createStripeRefund(context.Background(), order{ID: 42, Payment: "pi_example"}, 400, "test")
	if err != nil || got.Status != "pending" || got.Amount != 400 {
		t.Fatalf("refund response %+v: %v", got, err)
	}
}

func TestRefundNotificationRequiresMiddlewareAck(t *testing.T) {
	t.Setenv("GOPAY_V3_ORIGIN", "https://middleware.example")
	t.Setenv("GOPAY_V3_APP_ID", "test-app")
	t.Setenv("GOPAY_V3_TOKEN", "test-token")
	for _, body := range []string{`{"data":{"duplicate":true}}`, `{"success":true}`} {
		a := &app{base: "https://buy.freevpn.fyi", hc: &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v3/application/woocommerce/order/refund" ||
				r.Header.Get("X-App-Id") != "test-app" || r.Header.Get("X-App-Token") != "test-token" ||
				r.Header.Get("Idempotency-Key") != "https://buy.freevpn.fyi/refund/re_example/2" {
				t.Error("unexpected middleware request")
			}
			var payload refundNotification
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Event != "woocommerce_order_refunded" ||
				payload.Order.ID != 42 || payload.Refund.ID != "re_example" || payload.Refund.Status != "succeeded" || payload.Refund.Amount != 400 ||
				payload.Order.CheckoutSource != "app" || payload.Order.BillingEmail != "test-device@apple.com" || payload.Tracking.DeviceID != "test-device" {
				t.Errorf("unexpected notification %+v: %v", payload, err)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
		var payload refundNotification
		payload.Order.ID = 42
		payload.setBuyer(order{Source: "app", Device: "test-device", Email: "different@example.com"})
		payload.Refund.ID, payload.Refund.Version, payload.Refund.Status, payload.Refund.Amount = "re_example", 2, "succeeded", 400
		err := a.sendRefundNotification(context.Background(), payload)
		if (err == nil) != strings.Contains(body, "duplicate") {
			t.Errorf("notification result for %s: %v", body, err)
		}
	}
	var web refundNotification
	web.setBuyer(order{Source: "web", Email: "buyer@example.com"})
	if web.Order.CheckoutSource != "web" || web.Order.BillingEmail != "buyer@example.com" || web.Tracking.DeviceID != "" {
		t.Fatal("web purchase did not keep its billing email")
	}
}
