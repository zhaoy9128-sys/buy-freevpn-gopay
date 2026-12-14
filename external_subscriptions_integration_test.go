package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func testExternalSubscriptionAPI(t *testing.T, a *app, cfg dukPayConfig, platform *rsa.PrivateKey) {
	t.Helper()
	oldClient := a.hc
	defer func() { a.hc = oldClient }()
	creates := 0
	reverse := dukPayConfig{SecretID: cfg.SecretID, MerchantPrivate: platform, PlatformPublic: &cfg.MerchantPrivate.PublicKey}
	a.hc = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		var raw []byte
		if r.URL.Host == "api.stripe.com" {
			switch {
			case strings.HasSuffix(r.URL.Path, "/checkout/sessions"):
				_ = r.ParseForm()
				if r.PostForm.Get("mode") != "subscription" || r.PostForm.Get("line_items[0][price_data][recurring][interval]") != "month" || r.PostForm.Get("line_items[0][price_data][recurring][interval_count]") != "3" {
					t.Fatal("Stripe Checkout did not use the quarterly interval")
				}
				raw = []byte(`{"id":"cs_test_subscription_api","url":"https://checkout.stripe.com/c/pay/subscription"}`)
			case strings.HasSuffix(r.URL.Path, "/subscriptions/sub_test_payapi"):
				if r.Method == "POST" {
					_ = r.ParseForm()
					if r.PostForm.Get("cancel_at_period_end") != "true" {
						t.Fatal("Stripe cancellation did not preserve the billing period")
					}
					raw = []byte(`{"id":"sub_test_payapi","status":"active","cancel_at_period_end":true,"current_period_end":1800000000}`)
				} else {
					raw = []byte(`{"id":"sub_test_payapi","status":"active","current_period_end":1800000000}`)
				}
			default:
				t.Fatal("unexpected Stripe test request", r.URL.Path)
			}
		} else {
			api, key, stamp := r.Header.Get("X-DUKPAY-API"), r.Header.Get("X-DUKPAY-REQ-KEY"), r.Header.Get("X-DUKPAY-TIMESTAMP")
			var envelope dukPayEnvelope
			if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
				t.Fatal(err)
			}
			plain, err := dukPayDecrypt(reverse, key, api, envelope)
			if err != nil {
				t.Fatal(err)
			}
			var response string
			switch api {
			case "accountCreate":
				creates++
				if !strings.Contains(string(plain), `"authorizationMode":"NONE"`) || !strings.Contains(string(plain), `"paymentMethod":"YOOMONEY"`) {
					t.Fatal("unexpected DukPay account setup")
				}
				response = `{"accountId":"duk-sandbox-account","status":"success"}`
			case "subscriptionCreate":
				creates++
				if !strings.Contains(string(plain), `"amount":"100.00"`) || !strings.Contains(string(plain), `"interval":"month"`) {
					t.Fatal("unexpected DukPay subscription request")
				}
				response = `{"subscriptionId":"duk-sandbox-subscription","status":"init","channelAttrs":{"authUrl":"https://pay.dukpay.test/subscribe"}}`
			case "subscriptionCancel":
				raw = []byte(`{"code":"0"}`)
			default:
				t.Fatal("unexpected DukPay test request", api)
			}
			if raw == nil {
				_, encrypted, e := a.dukPayEncrypt(reverse, key, api, []byte(response))
				if e != nil {
					t.Fatal(e)
				}
				raw, _ = json.Marshal(map[string]any{"code": 0, "data": json.RawMessage(encrypted)})
			}
			h.Set("X-DUKPAY-RESP-SIGN", dukPayTestSign(t, platform, cfg.SecretID, key, stamp, api, raw))
		}
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})}
	create := func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/subscriptions/"+method, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), paymentAPIClientContext{}, paymentAPIClient{ID: "api-test-a"}))
		w := httptest.NewRecorder()
		createPaymentAPIForProvider(method+"-subscription")(a, w, r)
		return w
	}
	readID := func(w *httptest.ResponseRecorder) int64 {
		t.Helper()
		if w.Code != 200 {
			t.Fatal("failed to initialize subscription", w.Code, w.Body.String())
		}
		var data struct{ Data struct{ ID int64 } }
		if json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Data.ID == 0 {
			t.Fatal("missing order ID")
		}
		return data.Data.ID
	}
	ctx := context.Background()
	stripeBody := `{"request_id":"subscription-stripe-qa","product":"Subscription QA","product_code":"qa-stripe","email":"buyer@example.com","amount":"8.99","interval":"quarter","interval_count":1}`
	stripeOrder := readID(create("stripe", stripeBody))
	if w := create("stripe", strings.Replace(stripeBody, "subscription-stripe-qa", "duplicate-stripe-qa", 1)); w.Code != 409 {
		t.Fatal("accepted a duplicate subscription", w.Code)
	}
	invoice := stripeInvoice{ID: "in_external_first", Subscription: "sub_test_payapi", Customer: "cus_external", Currency: "usd", Status: "paid", BillingReason: "subscription_create", AmountPaid: 899, PaymentIntent: "pi_external_first"}
	invoice.SubscriptionDetails.Metadata = map[string]string{"gopay_order": strconv.FormatInt(stripeOrder, 10)}
	if err := a.finishInvoice(ctx, invoice); err != nil {
		t.Fatal(err)
	}
	invoice.ID, invoice.PaymentIntent, invoice.BillingReason = "in_external_renewal", "pi_external_renewal", "subscription_cycle"
	if err := a.finishInvoice(ctx, invoice); err != nil {
		t.Fatal(err)
	}
	dukBody := `{"request_id":"subscription-duk-qa","product":"DukPay subscription QA","product_code":"qa-duk","email":"buyer@example.com","amount":"100.00","currency":"RUB","region":"RU","client_ip":"77.88.8.8","device_id":"qa-device","interval":"month"}`
	dukOrder := readID(create("dukpay", dukBody))
	if readID(create("dukpay", dukBody)) != dukOrder || creates != 2 {
		t.Fatal("DukPay retry created another subscription")
	}
	charge := dukPaySubscriptionCharge{AccountID: "duk-sandbox-account", SubscriptionID: "duk-sandbox-subscription", OrderNo: "duk-first-term", Amount: "100.000000", Currency: "RUB", Term: "1", Status: "success", PeriodEnd: "2027-01-10 08:00:00"}
	if err := a.applyDukPaySubscriptionCharge(ctx, charge, true); err != nil {
		t.Fatal(err)
	}
	charge.OrderNo, charge.Term, charge.PeriodEnd = "duk-renewal-term", "2", "2027-02-10 08:00:00"
	for range 2 {
		if err := a.applyDukPaySubscriptionCharge(ctx, charge, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, orderID := range []int64{stripeOrder, dukOrder} {
		var subID int64
		if err := a.db.QueryRow("SELECT subscription_id FROM orders WHERE id=$1 AND status='completed'", orderID).Scan(&subID); err != nil {
			t.Fatal(err)
		}
		var queued int
		if err := a.db.QueryRow(`SELECT count(*) FROM payment_api_deliveries d JOIN orders o ON o.id=d.order_id WHERE o.subscription_id=$1 AND o.api_client_id='api-test-a'`, subID).Scan(&queued); err != nil || queued != 2 {
			t.Fatalf("expected one first-payment and one renewal notification: %d %v", queued, err)
		}
		cancel := func(client string) *httptest.ResponseRecorder {
			id := strconv.FormatInt(subID, 10)
			r := httptest.NewRequest("POST", "/api/v1/subscriptions/"+id+"/cancel", nil)
			r.SetPathValue("id", id)
			r = r.WithContext(context.WithValue(ctx, paymentAPIClientContext{}, paymentAPIClient{ID: client}))
			w := httptest.NewRecorder()
			a.cancelPaymentAPISubscription(w, r)
			return w
		}
		if w := cancel("api-test-b"); w.Code != 404 {
			t.Fatal("cross-client cancellation was accepted")
		}
		if w := cancel("api-test-a"); w.Code != 200 || !strings.Contains(w.Body.String(), `"auto_renew":false`) {
			t.Fatal("period-end cancellation failed", w.Code, w.Body.String())
		}
	}
}
