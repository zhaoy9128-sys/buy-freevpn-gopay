package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func testExternalSubscriptionAPI(t *testing.T, a *app, cfg dukPayConfig, platform *rsa.PrivateKey) {
	t.Helper()
	oldClient := a.hc
	defer func() { a.hc = oldClient }()
	creates := 0
	catalogTest := false
	dukSubscriptionInactive := true
	expiredSessionObserved := false
	failExpiredCreation := false
	var expiredIdempotencyKeys []string
	checkoutSessionPaths := map[string]string{}
	reverse := dukPayConfig{SecretID: cfg.SecretID, MerchantPrivate: platform, PlatformPublic: &cfg.MerchantPrivate.PublicKey}
	a.hc = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		var raw []byte
		if r.URL.Host == "api.stripe.com" {
			switch {
			case strings.Contains(r.URL.Path, "/checkout/sessions"):
				if r.Method == http.MethodGet {
					if strings.HasSuffix(r.URL.Path, "/cs_test_expired_catalog") {
						expiredSessionObserved = true
						raw = []byte(`{"id":"cs_test_expired_catalog","status":"expired","payment_status":"unpaid"}`)
					} else {
						id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
						path := checkoutSessionPaths[id]
						raw = []byte(`{"id":"` + id + `","status":"open","url":"https://checkout.stripe.com/c/pay/` + path + `"}`)
					}
					break
				}
				_ = r.ParseForm()
				if catalogTest {
					if expiredSessionObserved {
						expiredIdempotencyKeys = append(expiredIdempotencyKeys, r.Header.Get("Idempotency-Key"))
						if failExpiredCreation {
							failExpiredCreation = false
							return &http.Response{StatusCode: http.StatusBadGateway, Header: h, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
						}
					}
					if r.PostForm.Get("mode") != "payment" && (r.PostForm.Get("mode") != "subscription" || r.PostForm.Get("line_items[0][price_data][recurring][interval]") != "month") {
						t.Fatal(r.PostForm)
					}
					id, path := "cs_test_catalog_"+r.PostForm.Get("client_reference_id"), r.PostForm.Get("mode")
					if expiredSessionObserved {
						id, path = "cs_test_catalog_"+r.PostForm.Get("client_reference_id"), r.PostForm.Get("client_reference_id")
						expiredSessionObserved = false
					}
					checkoutSessionPaths[id] = path
					raw = []byte(`{"id":"` + id + `","url":"https://checkout.stripe.com/c/pay/` + path + `"}`)
					break
				}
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
			case "orderCreateV2":
				if !catalogTest || !strings.Contains(string(plain), `"paymentMethod":"YOOMONEY"`) {
					t.Fatal(string(plain))
				}
				var data struct{ BusinessNo string }
				if json.Unmarshal(plain, &data) != nil {
					t.Fatal("bad payload")
				}
				response = `{"orderNo":"web-pay","businessNo":"` + data.BusinessNo + `","currency":"RUB","orderAmount":"100.00","status":"init","channelAttrs":{"checkoutUrl":"https://pay.dukpay.test/pay"}}`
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
			case "subscriptionQuery":
				if !strings.Contains(string(plain), `"subscriptionId":"duk-sandbox-subscription"`) {
					t.Fatal("subscription status query did not use the saved DukPay ID")
				}
				if dukSubscriptionInactive {
					response = `{"accountId":"duk-sandbox-account","subscriptionId":"duk-sandbox-subscription","status":"inactive","currentTerm":0,"plans":[]}`
				} else {
					response = `{"accountId":"duk-sandbox-account","subscriptionId":"duk-sandbox-subscription","status":"subscribing","currentTerm":1,"plans":[{"termNo":1,"amount":"100.00","status":"success","endTime":1799539200}]}`
				}
			case "subscriptionCancel":
				raw = []byte(`{"code":"0"}`)
			default:
				t.Fatal("unexpected DukPay test request", api)
			}
			if catalogTest {
				response = strings.ReplaceAll(response, "duk-sandbox-", "duk-catalog-")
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
	if err := a.reconcileDukPaySubscription(ctx, dukOrder, true); err != nil {
		t.Fatal("DukPay inactive authorization state could not be queried", err)
	}
	var reconciledStatus string
	if err := a.db.QueryRow("SELECT status FROM orders WHERE id=$1", dukOrder).Scan(&reconciledStatus); err != nil || reconciledStatus != "pending" {
		t.Fatal("a not-yet-authorized subscription was incorrectly closed", reconciledStatus, err)
	}
	dukSubscriptionInactive = false
	if err := a.reconcileDukPaySubscription(ctx, dukOrder, true); err != nil {
		t.Fatal("DukPay signed subscription query did not recover the successful first payment", err)
	}
	var reconciledSubscription int64
	if err := a.db.QueryRow("SELECT status,subscription_id FROM orders WHERE id=$1", dukOrder).Scan(&reconciledStatus, &reconciledSubscription); err != nil || reconciledStatus != "completed" || reconciledSubscription == 0 {
		t.Fatal("DukPay first-term query did not activate the local order", reconciledStatus, reconciledSubscription, err)
	}
	charge := dukPaySubscriptionCharge{AccountID: "duk-sandbox-account", SubscriptionID: "duk-sandbox-subscription", OrderNo: "duk-first-term", Amount: "100.000000", Currency: "RUB", Term: "1", Status: "success", PeriodEnd: "2027-01-10 08:00:00"}
	if err := a.applyDukPaySubscriptionCharge(ctx, charge, true); err != nil {
		t.Fatal("late DukPay first-term callback was not safely deduplicated", err)
	}
	var providerOrder string
	if err := a.db.QueryRow("SELECT provider_order FROM dukpay_subscription_charges WHERE order_id=$1 AND term_no=1", dukOrder).Scan(&providerOrder); err != nil || providerOrder != "duk-first-term" {
		t.Fatal("late DukPay callback was not linked to the reconciled term", providerOrder, err)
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
	var liveOrderID int64
	if err := a.db.QueryRow(`INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,period,interval_count,status,payment_method,test_mode,api_requested_method)
		VALUES($1,'duk-live-dedup','DukPay live dedup test',10000,'rub','web','live-dedup@example.com','month',1,'pending','dukpay',false,'dukpay-subscription') RETURNING id`, token()).Scan(&liveOrderID); err != nil {
		t.Fatal("could not create live-mode deduplication fixture", err)
	}
	if _, err := a.db.Exec(`INSERT INTO dukpay_subscriptions(order_id,account_id,provider_id,subscription_requested)
		VALUES($1,'live:duk-live-account','live:duk-live-subscription',true)`, liveOrderID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO dukpay_subscription_charges(order_id,term_no,provider_order)
		VALUES($1,1,'live:reconcile:duk-live-subscription:1')`, liveOrderID); err != nil {
		t.Fatal(err)
	}
	liveCharge := dukPaySubscriptionCharge{AccountID: "duk-live-account", SubscriptionID: "duk-live-subscription", OrderNo: "duk-live-order-1", Amount: "100.00", Currency: "RUB", Term: "1", Status: "success", PeriodEnd: "1799539200"}
	for range 2 {
		if err := a.applyDukPaySubscriptionCharge(ctx, liveCharge, false); err != nil {
			t.Fatal("live DukPay lookup and callback were not safely deduplicated", err)
		}
	}
	var liveProviderOrder string
	if err := a.db.QueryRow(`SELECT provider_order FROM dukpay_subscription_charges WHERE order_id=$1 AND term_no=1`, liveOrderID).Scan(&liveProviderOrder); err != nil || liveProviderOrder != "live:duk-live-order-1" {
		t.Fatal("live reconciliation reference was not replaced with the verified provider order", liveProviderOrder, err)
	}
	catalogTest = true
	if _, err := a.db.Exec(`INSERT INTO products(slug,name,currency,amount,one_time,active) VALUES('direct-test','Direct test','rub',10000,true,true);
        INSERT INTO plans(product_id,scheme,period,interval_count,amount,active,product_code) SELECT id,'month_1','month',1,10000,true,'direct-sku' FROM products WHERE slug='direct-test'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, mode, link string }{
		{"stripe", "", "https://checkout.stripe.com/c/pay/payment"}, {"stripe", "&subscribe=1&scheme_id=month_1", "https://checkout.stripe.com/c/pay/subscription"},
		{"yoomoney", "", "https://pay.dukpay.test/pay"}, {"yoomoney", "&subscribe=1&scheme_id=month_1", "https://pay.dukpay.test/subscribe"},
	} {
		r := httptest.NewRequest("GET", "/checkout/?source=web&product=direct-test&userid=42&email="+tc.method+"%40example.com&amount=100.00&currency=RUB&payment_method="+tc.method+tc.mode, nil)
		r.RemoteAddr = "77.88.8.8:5555"
		w := httptest.NewRecorder()
		a.checkout(w, r)
		if w.Code != 303 || w.Header().Get("Location") != tc.link {
			t.Fatal(tc, w.Code, w.Body.String(), w.Header().Get("Location"))
		}
		if tc.mode != "" {
			r.AddCookie(w.Result().Cookies()[0])
		}
		if tc.mode != "" {
			retry := httptest.NewRecorder()
			a.checkout(retry, r)
			if retry.Code != 303 || retry.Header().Get("Location") != tc.link {
				t.Fatal("retry", retry.Code, retry.Body.String())
			}
			newBrowser := httptest.NewRequest(http.MethodGet, r.URL.String(), nil)
			newBrowser.RemoteAddr = r.RemoteAddr
			resume := httptest.NewRecorder()
			a.checkout(resume, newBrowser)
			if resume.Code != http.StatusSeeOther || resume.Header().Get("Location") != tc.link {
				t.Fatal("another browser did not resume pending checkout", resume.Code, resume.Body.String())
			}
			if tc.method == "stripe" {
				if _, err := a.db.Exec("UPDATE orders SET status='failed' WHERE email='stripe@example.com' AND product_slug='direct-test' AND period<>''"); err != nil {
					t.Fatal(err)
				}
				reopen := httptest.NewRecorder()
				a.checkout(reopen, r)
				if reopen.Code != http.StatusSeeOther || reopen.Header().Get("Location") != tc.link {
					t.Fatal("a closed order prevented reopening the product link", reopen.Code, reopen.Body.String())
				}
			}
		}
	}
	appEmail := "app-device-123@apple.com"
	appRequest := httptest.NewRequest("GET", "/checkout/?product=direct-test&email="+url.QueryEscape(appEmail)+"&subscribe=1&scheme_id=month_1&amount=100.00&currency=RUB&payment_method=stripe", nil)
	appRequest.RemoteAddr = "77.88.8.8:5555"
	appResponse := httptest.NewRecorder()
	a.checkout(appResponse, appRequest)
	if appResponse.Code != http.StatusSeeOther {
		t.Fatal("device-alias email did not open checkout", appResponse.Code, appResponse.Body.String())
	}
	var appSource, appDevice string
	if err := a.db.QueryRow("SELECT source,device_id FROM orders WHERE email=$1 AND product_slug='direct-test' ORDER BY id DESC LIMIT 1", appEmail).Scan(&appSource, &appDevice); err != nil || appSource != "app" || appDevice != "app-device-123" {
		t.Fatal("device alias was not linked to the app order", appSource, appDevice, err)
	}
	var directProductID int64
	if err := a.db.QueryRow("SELECT id FROM products WHERE slug='direct-test'").Scan(&directProductID); err != nil {
		t.Fatal(err)
	}
	expiredKey := token()
	if _, err := a.db.Exec(`INSERT INTO orders(checkout_key,product_id,product_slug,product_name,amount,currency,source,email,scheme,period,interval_count,status,payment_method,stripe_session,test_mode,recurring_amount)
		VALUES($1,$2,'direct-test','Direct test',10000,'usd','web','retry-expired@example.com','month_1','month',1,'pending','stripe','cs_test_expired_catalog',true,10000)`, expiredKey, directProductID); err != nil {
		t.Fatal(err)
	}
	expiredOrder, err := scanOrder(a.db.QueryRow("SELECT "+orderFields+" FROM orders WHERE checkout_key=$1", expiredKey))
	if err != nil {
		t.Fatal(err)
	}
	failExpiredCreation = true
	if _, err := a.checkoutSession(ctx, expiredOrder); err == nil {
		t.Fatal("replacement checkout failure was ignored")
	}
	var retainedSession string
	if err := a.db.QueryRow("SELECT stripe_session FROM orders WHERE id=$1", expiredOrder.ID).Scan(&retainedSession); err != nil || retainedSession != expiredOrder.Session {
		t.Fatal("provider failure lost the expired session used for retry idempotency", retainedSession, err)
	}
	reopened, err := a.checkoutSession(ctx, expiredOrder)
	wantSession := "cs_test_catalog_" + strconv.FormatInt(expiredOrder.ID, 10)
	wantURL := "https://checkout.stripe.com/c/pay/" + strconv.FormatInt(expiredOrder.ID, 10)
	if err != nil || reopened.ID != wantSession || reopened.URL != wantURL {
		t.Fatal("expired Stripe checkout was not reopened", reopened, err)
	}
	if len(expiredIdempotencyKeys) != 2 || expiredIdempotencyKeys[0] == "" || expiredIdempotencyKeys[0] != expiredIdempotencyKeys[1] {
		t.Fatal("expired checkout retry changed the provider idempotency key", expiredIdempotencyKeys)
	}
	charge.AccountID, charge.SubscriptionID = "duk-catalog-account", "duk-catalog-subscription"
	for _, term := range []string{"1", "2", "2"} {
		charge.OrderNo = "web-term-" + term
		charge.Term = json.Number(term)
		if err := a.applyDukPaySubscriptionCharge(ctx, charge, true); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var subID int64
	if err := a.db.QueryRow(`SELECT count(*),coalesce(max(o.subscription_id),0) FROM orders o JOIN deliveries d ON d.order_id=o.id WHERE o.product_slug='direct-test' AND o.user_id='42' AND o.scheme='month_1' AND o.catalog_product_code='direct-sku' AND o.payment_method='dukpay' AND o.status='completed' AND d.destination='middleware'`).Scan(&count, &subID); err != nil || count != 2 || subID == 0 {
		t.Fatal(count, subID, err)
	}
	result, err := a.cancelSubscriptionForOwner(ctx, subID, "catalog-cancel")
	if err != nil || !result.CancelAtPeriodEnd || result.EffectiveAt == "" {
		t.Fatal(result, err)
	}
	if err = a.db.QueryRow("SELECT count(*) FROM subscription_syncs WHERE subscription_id=$1", subID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
