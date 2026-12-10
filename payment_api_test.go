package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestPaymentAPIExactDecimalAmounts(t *testing.T) {
	for raw, want := range map[string]int64{"0.01": 1, "2.99": 299, "1.1": 110, "1003": 100300, "999999.99": 99999999} {
		got, err := parseAPIAmount(raw)
		if err != nil || got != want {
			t.Fatalf("%q: %d %v", raw, got, err)
		}
	}
	for _, raw := range []string{"0", "-1", "NaN", "1e3", "1.001", "1,000", "1000000.00", " 2.99"} {
		if _, err := parseAPIAmount(raw); err == nil {
			t.Errorf("accepted invalid amount %q", raw)
		}
	}
	a := app{}
	w := httptest.NewRecorder()
	a.paymentAPIAuth(func(http.ResponseWriter, *http.Request) { t.Fatal("unauthenticated request reached handler") })(w, httptest.NewRequest("POST", "/api/v1/payments", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestAPIGatewayRegionRouting(t *testing.T) {
	a := &app{}
	for _, tc := range []struct{ region, method string }{{"RU", "dukpay"}, {"US", "stripe"}, {"CN", "stripe"}, {"", "stripe"}} {
		got := a.apiPaymentMethods(order{TestMode: true}, tc.region)
		if len(got) != 1 || got[0].Code != tc.method {
			t.Fatalf("region %q routed to %#v; want %s", tc.region, got, tc.method)
		}
	}
	if paymentRegion("RUS") != "" || paymentRegion("ZZ") != "" || paymentRegion("ru") != "RU" {
		t.Fatal("invalid/normalized country code handling changed")
	}
}

func TestAPIExplicitGatewayOverridesRegionRouting(t *testing.T) {
	for _, tc := range []struct {
		requested, region, want string
	}{
		{"stripe", "RU", "stripe"},
		{"stripe", "US", "stripe"},
		{"dukpay", "RU", "dukpay"},
		{"dukpay", "US", "dukpay"},
		{"auto", "RU", "dukpay"},
		{"auto", "US", "stripe"},
	} {
		if got := apiPaymentMethod(tc.requested, tc.region); got != tc.want {
			t.Errorf("apiPaymentMethod(%q, %q) = %q, want %q", tc.requested, tc.region, got, tc.want)
		}
	}
}

func testPaymentAPIDatabaseLifecycle(t *testing.T, a *app) {
	t.Helper()
	ctx := context.Background()
	secret := strings.Repeat("api-test-", 8)
	for _, id := range []string{"api-test-a", "api-test-b", "website-shadowgo.org"} {
		sealed, err := sealSetting(secret, "payment-api:"+id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = a.db.Exec(`INSERT INTO payment_api_clients(id,name,token_hash,token_encrypted,callback,test_callback) VALUES($1,$1,$2,$3,'https://production.invalid/notify','https://sandbox.invalid/notify')`, id, hashToken(secret), sealed); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, client, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Client-Id", client)
		r.Header.Set("Authorization", "Bearer "+secret)
		r.SetPathValue("id", strings.TrimPrefix(path, "/api/v1/payments/"))
		w := httptest.NewRecorder()
		a.paymentAPIAuth(handler)(w, r)
		return w
	}
	body := `{"request_id":"external-order-001","product":"Any website product","product_code":"arbitrary-product","email":"api-buyer@example.com","amount":"3.47","currency":"USD","region":"RU"}`
	// Website-style IDs are fixed tenant identities, including dots. They must
	// pass authentication while still rejecting another tenant's credentials.
	dotted := call("GET", "/api/v1/payments/0", "website-shadowgo.org", "", func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(paymentAPIClientContext{}).(paymentAPIClient).ID != "website-shadowgo.org" {
			t.Fatal("dotted client ID resolved to another tenant")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if dotted.Code != http.StatusNoContent {
		t.Fatalf("dotted client authentication: %d %s", dotted.Code, dotted.Body.String())
	}
	dottedWrong := httptest.NewRequest("GET", "/api/v1/payments/0", nil)
	dottedWrong.Header.Set("X-Client-Id", "website-shadowgo.org")
	dottedWrong.Header.Set("Authorization", "Bearer incorrect-token")
	dottedRejected := httptest.NewRecorder()
	a.paymentAPIAuth(func(http.ResponseWriter, *http.Request) { t.Fatal("incorrect dotted client token accepted") })(dottedRejected, dottedWrong)
	if dottedRejected.Code != http.StatusUnauthorized {
		t.Fatal("incorrect dotted client token was not rejected", dottedRejected.Code)
	}
	stripeHandler := a.withStripe("test", createPaymentAPIForProvider("stripe"))
	w := call("POST", "/api/v1/payments/stripe", "api-test-a", body, stripeHandler)
	if w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var reply struct {
		Success bool
		Data    struct {
			ID              int64
			Amount, Product string
			Method          string `json:"payment_method"`
			Region          string `json:"region"`
			URL             string `json:"payment_url"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || !reply.Success || reply.Data.Amount != "3.47" || reply.Data.Product != "Any website product" || reply.Data.URL == "" {
		t.Fatalf("invalid create response: %s %v", w.Body.String(), err)
	}
	if reply.Data.Method != "stripe" || reply.Data.Region != "RU" || !strings.HasPrefix(reply.Data.URL, "https://checkout.stripe.com/") {
		t.Fatalf("API did not return the selected provider checkout: %s", w.Body.String())
	}
	id := reply.Data.ID
	oldGeo := paymentGeoClient
	defer func() { paymentGeoClient = oldGeo }()
	paymentGeoClient = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		country := "RU"
		if strings.Contains(r.URL.Path, "8.8.4.4") {
			country = "US"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"country_code":"` + country + `"}`))}, nil
	})}
	w = call("POST", "/api/v1/payments/stripe", "api-test-a", body, stripeHandler)
	if w.Code != 200 {
		t.Fatal("retry failed", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"payment_url":"https://checkout.stripe.com/`) || strings.Contains(w.Body.String(), "/pay/?key=") {
		t.Fatalf("idempotent retry did not return the provider checkout: %s", w.Body.String())
	}
	var count int
	if err := a.db.QueryRow("SELECT count(*) FROM orders WHERE api_client_id='api-test-a' AND external_checkout_id='external-order-001'").Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate order created", err, count)
	}
	w = call("POST", "/api/v1/payments/stripe", "api-test-a", strings.Replace(body, "3.47", "3.48", 1), stripeHandler)
	if w.Code != 409 {
		t.Fatal("idempotency conflict not rejected", w.Code)
	}
	path := "/api/v1/payments/" + strconv.FormatInt(id, 10)
	w = call("GET", path, "api-test-b", "", a.getPaymentAPI)
	if w.Code != 404 {
		t.Fatal("another website read this order", w.Code)
	}
	w = call("GET", path, "api-test-a", "", a.getPaymentAPI)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"payment_url":"https://checkout.stripe.com/`) {
		t.Fatal("pending payment query did not return the provider checkout", w.Code, w.Body.String())
	}
	o, err := scanOrder(a.db.QueryRow("SELECT "+orderFields+" FROM orders WHERE id=$1", id))
	if err != nil {
		t.Fatal(err)
	}
	s := stripeSession{ID: o.Session, Mode: "payment", PaymentStatus: "paid", PaymentIntent: "pi_api_test", Currency: "usd", AmountTotal: 347, Metadata: map[string]string{"gopay_order": strconv.FormatInt(id, 10)}}
	for range 2 {
		if err = a.finishOneTime(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err = a.db.QueryRow("SELECT count(*) FROM deliveries WHERE order_id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal("dynamic product leaked into middleware pipeline", err, count)
	}
	if err = a.db.QueryRow("SELECT count(*) FROM payment_api_deliveries WHERE order_id=$1", id).Scan(&count); err != nil || count != 1 {
		t.Fatal("API callback not queued exactly once", err, count)
	}
	oldClient := publicCallbackClient
	defer func() { publicCallbackClient = oldClient }()
	publicCallbackClient = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "sandbox.invalid" || r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("wrong callback target or credentials")
		}
		var p map[string]any
		if json.NewDecoder(r.Body).Decode(&p) != nil || p["event"] != "payment.completed" {
			t.Error("invalid callback event")
		}
		data, _ := p["data"].(map[string]any)
		if data["amount"] != "3.47" || data["paid"] != true || data["test_mode"] != true {
			t.Error("callback lost amount/paid/test mode")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(`{"success":true}`))}, nil
	})}
	if err = a.sendPaymentAPI(ctx, id); err != nil {
		t.Fatal(err)
	}
	w = call("GET", path, "api-test-a", "", a.getPaymentAPI)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"paid":true`) {
		t.Fatal("paid status unavailable", w.Code, w.Body.String())
	}
	for _, view := range []string{"payment_logs", "payments", "orders"} {
		r := httptest.NewRequest("GET", "/admin/?view="+view, nil)
		w := httptest.NewRecorder()
		a.dashboard(w, r)
		if w.Code != 200 {
			t.Fatal("API orders broke admin", view, w.Code, w.Body.String())
		}
	}
}
