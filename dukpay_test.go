package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDukPayPeriodEndParsing(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "unix seconds", raw: `{"endTime":1799539200}`, want: "2027-01-10T00:00:00Z"},
		{name: "unix milliseconds", raw: `{"endTime":1799539200000}`, want: "2027-01-10T00:00:00Z"},
		{name: "seconds as string", raw: `{"endTime":"1799539200"}`, want: "2027-01-10T00:00:00Z"},
		{name: "milliseconds as string", raw: `{"endTime":"1799539200000"}`, want: "2027-01-10T00:00:00Z"},
		{name: "RFC3339", raw: `{"endTime":"2027-01-10T00:00:00Z"}`, want: "2027-01-10T00:00:00Z"},
		{name: "UTC+8 date", raw: `{"endTime":"2027-01-10 08:00:00"}`, want: "2027-01-10T00:00:00Z"},
		{name: "zero timestamp", raw: `{"endTime":0}`, wantErr: true},
		{name: "negative timestamp", raw: `{"endTime":-1799539200}`, wantErr: true},
		{name: "unsupported timestamp width", raw: `{"endTime":17995392000}`, wantErr: true},
		{name: "empty value", raw: `{"endTime":null}`, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var response struct {
				End dukPayTimeValue `json:"endTime"`
			}
			if err := json.Unmarshal([]byte(test.raw), &response); err != nil {
				if test.wantErr {
					return
				}
				t.Fatal(err)
			}
			got, err := parseDukPayPeriodEnd(response.End)
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected invalid timestamp, got %s", got)
				}
				return
			}
			if err != nil || got.Format(time.RFC3339) != test.want {
				t.Fatalf("got %s, %v, want %s", got.Format(time.RFC3339), err, test.want)
			}
		})
	}
}

func testDukPayKeys(t *testing.T) (dukPayConfig, *rsa.PrivateKey) {
	t.Helper()
	merchant, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	platform, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	return dukPayConfig{SecretID: "dukpay-mock-id", MerchantPrivate: merchant, PlatformPublic: &platform.PublicKey}, platform
}
func dukPayTestSign(t *testing.T, key *rsa.PrivateKey, id, req, stamp, api string, b []byte) string {
	t.Helper()
	h := sha256.Sum256([]byte(id + req + stamp + api + string(b)))
	sig, e := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if e != nil {
		t.Fatal(e)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func TestDukPaySubscriptionAuthorizationLink(t *testing.T) {
	const link = "https://yoomoney.ru/checkout?orderId=demo&lang=ru"
	for _, tc := range []struct {
		name  string
		raw   string
		valid bool
	}{
		{"channel attributes", `{"subscriptionId":"sub-1","status":"init","channelAttrs":{"authUrl":"` + link + `"}}`, true},
		{"legacy", `{"subscriptionId":"sub-1","authUrl":"` + link + `"}`, true},
		{"prefer channel", `{"subscriptionId":"sub-1","authUrl":"https://example.com/legacy","channelAttrs":{"authUrl":"` + link + `"}}`, true},
		{"missing id", `{"channelAttrs":{"authUrl":"` + link + `"}}`, false},
		{"missing link", `{"subscriptionId":"sub-1","channelAttrs":{}}`, false},
		{"invalid link", `{"subscriptionId":"sub-1","channelAttrs":{"authUrl":"http://example.com"}}`, false},
		{"malformed", `{"subscriptionId":`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, got, err := parseDukPaySubscriptionLink([]byte(tc.raw))
			if tc.valid {
				if err != nil || id != "sub-1" || got != link {
					t.Fatalf("unexpected subscription response: %q, %q, %v", id, got, err)
				}
			} else if err == nil || id != "" || got != "" {
				t.Fatal("accepted invalid authorization response")
			}
		})
	}
}

func TestDukPayV2Protocol(t *testing.T) {
	cfg, platform := testDukPayKeys(t)
	var a app
	_, b, e := a.dukPayEncrypt(cfg, "req-001", "orderCreateV2", []byte(`{"businessNo":"test"}`))
	if e != nil {
		t.Fatal(e)
	}
	var env dukPayEnvelope
	json.Unmarshal(b, &env)
	reverse := dukPayConfig{SecretID: cfg.SecretID, MerchantPrivate: platform, PlatformPublic: &cfg.MerchantPrivate.PublicKey}
	plain, e := dukPayDecrypt(reverse, "req-001", "orderCreateV2", env)
	if e != nil || string(plain) != `{"businessNo":"test"}` {
		t.Fatal("provider could not decrypt", e)
	}
	if _, e = dukPayDecrypt(reverse, "wrong-key", "orderCreateV2", env); e == nil {
		t.Fatal("wrong AAD accepted")
	}
	sig := dukPayTestSign(t, platform, cfg.SecretID, "req-001", "123", "orderCreateV2", b)
	if !dukPayVerify(cfg, "req-001", "123", "orderCreateV2", b, sig) || dukPayVerify(cfg, "req-001", "123", "orderCreateV2", append(b, ' '), sig) {
		t.Fatal("exact response body signature check failed")
	}
	a.hc = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		api := r.Header.Get("X-DUKPAY-API")
		req := r.Header.Get("X-DUKPAY-REQ-KEY")
		stamp := r.Header.Get("X-DUKPAY-TIMESTAMP")
		if r.URL.String() != dukPayTestEndpoint || r.Method != "POST" || r.Header.Get("X-DUKPAY-SIGN-VERSION") != "V2" {
			t.Fatal("wrong endpoint or protocol")
		}
		_, signature, _ := strings.Cut(r.Header.Get("Authorization"), ",Signature=")
		if !dukPayVerify(reverse, req, stamp, api, body, signature) {
			t.Fatal("invalid merchant request signature")
		}
		var request dukPayEnvelope
		json.Unmarshal(body, &request)
		if _, e := dukPayDecrypt(reverse, req, api, request); e != nil {
			t.Fatal(e)
		}
		response, _, e := a.dukPayEncrypt(reverse, req, api, []byte(`{"orderNo":"provider-1","businessNo":"test","currency":"USD","orderAmount":"1.25","status":"init"}`))
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := json.Marshal(map[string]any{"code": 0, "data": response})
		h := make(http.Header)
		h.Set("X-DUKPAY-RESP-SIGN", dukPayTestSign(t, platform, cfg.SecretID, req, stamp, api, raw))
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})}
	response, _, _, e := a.dukPayCall(context.Background(), cfg, "orderQueryV2", map[string]string{"businessNo": "test"})
	if e != nil || !strings.Contains(string(response), `"orderAmount":"1.25"`) {
		t.Fatal("mock encrypted API call failed", e)
	}
}

// Explicit operator-only probe. No credentials or key paths are in Git.
func TestDukPayTestEnvironmentProbe(t *testing.T) {
	dir := os.Getenv("GOPAY_DUKPAY_PROBE_DIR")
	if dir == "" {
		t.Skip("DukPay test credentials not supplied")
	}
	read := func(name string) string {
		b, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal("probe config missing:", name)
		}
		return strings.TrimSpace(string(b))
	}
	cfg := dukPayConfig{SecretID: read("secret_id.txt")}
	cfg.ProductID = strings.TrimSpace(os.Getenv("GOPAY_DUKPAY_PROBE_PRODUCT_ID"))
	var e error
	cfg.MerchantPrivate, e = decodeDukPayPrivate(read("merchant_private.pk8.b64"))
	if e != nil {
		t.Fatal("private key format", e)
	}
	cfg.PlatformPublic, e = decodeDukPayPublic(read("platform_public.b64"))
	if e != nil {
		t.Fatal("platform public key format", e)
	}
	a := app{hc: &http.Client{Timeout: 18 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	api := "orderQueryV2"
	var request any = map[string]string{"businessNo": "GP-PROBE-NOT-PAID-" + strconv.FormatInt(time.Now().Unix(), 10)}
	if os.Getenv("GOPAY_DUKPAY_PROBE_CREATE") == "1" {
		api = "orderCreateV2"
		method := os.Getenv("GOPAY_DUKPAY_PROBE_METHOD")
		if method == "" {
			method = "BANK_CARD"
		}
		currency := strings.TrimSpace(os.Getenv("GOPAY_DUKPAY_PROBE_CURRENCY"))
		if currency == "" {
			currency = "USD"
		}
		amount := strings.TrimSpace(os.Getenv("GOPAY_DUKPAY_PROBE_AMOUNT"))
		if amount == "" {
			amount = "1.00"
		}
		request = map[string]any{"businessNo": "GP-QA-" + strconv.FormatInt(time.Now().UnixNano(), 10), "country": "RUS", "currency": currency, "orderAmount": amount, "paymentMethod": method, "callbackUrl": "https://buy.freevpn.fyi/dukpay/webhook", "redirectUrl": "https://buy.freevpn.fyi/", "properties": map[string]string{"clientIp": "77.88.8.8", "device": "pc", "description": "DukPay test integration"}}
	}
	data, _, _, e := a.dukPayCall(context.Background(), cfg, api, request)
	if e != nil {
		t.Fatal("DukPay test query", e)
	}
	t.Log("DukPay test API response verified and decrypted; payload size", len(data))
	if api == "orderCreateV2" {
		var result dukPayOrderData
		if json.Unmarshal(data, &result) != nil {
			t.Fatal("invalid decoded order")
		}
		var attrs dukPayCreateAttrs
		_ = json.Unmarshal(result.ChannelAttrs, &attrs)
		t.Logf("DukPay test creation status=%s currency=%s amount=%s checkout_link=%t", result.Status, result.Currency, result.OrderAmount, dukPayCheckoutURL(attrs.CheckoutURL))
		if e = os.WriteFile(filepath.Join(dir, "probe-create-response.json"), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
}

func testDukPayDatabaseLifecycle(t *testing.T, a *app) {
	t.Helper()
	cfg, platform := testDukPayKeys(t)
	priv, _ := x509.MarshalPKCS8PrivateKey(cfg.MerchantPrivate)
	pub, _ := x509.MarshalPKIXPublicKey(cfg.PlatformPublic)
	sid, _ := sealSetting(cfg.SecretID, "dukpay-test:secret-id")
	pr, _ := sealSetting(base64.StdEncoding.EncodeToString(priv), "dukpay-test:merchant-private")
	pu, _ := sealSetting(base64.StdEncoding.EncodeToString(pub), "dukpay-test:platform-public")
	if _, e := a.db.Exec("INSERT INTO dukpay_test_settings(id,secret_id,merchant_private_key,platform_public_key,enabled) VALUES(true,$1,$2,$3,true)", sid, pr, pu); e != nil {
		t.Fatal(e)
	}
	testDukPayHostedAPI(t, a, cfg, platform)
	testExternalSubscriptionAPI(t, a, cfg, platform)
	var id int64
	key := token()
	if e := a.db.QueryRow("INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,api_client_id,test_mode,payment_method) VALUES($1,'mock','DukPay test',125,'usd','web','mock@example.com','api-test-a',true,'dukpay') RETURNING id", key).Scan(&id); e != nil {
		t.Fatal(e)
	}
	business := "GP" + strconv.FormatInt(id, 10)
	if _, e := a.db.Exec("INSERT INTO dukpay_payments(order_id,business_no,status) VALUES($1,$2,'unknown')", id, business); e != nil {
		t.Fatal(e)
	}
	incoming := dukPayOrderData{OrderNo: "mock-provider-1", BusinessNo: business, Status: "success", Currency: "USD", OrderAmount: "1.250000"}
	notify := func(data dukPayOrderData, tamper bool) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(data)
		reverse := dukPayConfig{SecretID: cfg.SecretID, MerchantPrivate: platform, PlatformPublic: &cfg.MerchantPrivate.PublicKey}
		_, b, e := a.dukPayEncrypt(reverse, "notify-001", "dukpay-callback", raw)
		if e != nil {
			t.Fatal(e)
		}
		req := httptest.NewRequest("POST", "/dukpay/webhook", bytes.NewReader(b))
		req.Header.Set("X-DUKPAY-API", "dukpay-callback")
		req.Header.Set("callback-type", "payment_order")
		req.Header.Set("X-DUKPAY-REQ-KEY", "notify-001")
		req.Header.Set("X-DUKPAY-TIMESTAMP", "123")
		sig := dukPayTestSign(t, platform, cfg.SecretID, "notify-001", "123", "dukpay-callback", b)
		if tamper {
			sig = "invalid"
		}
		req.Header.Set("X-DUKPAY-RESP-SIGN", sig)
		w := httptest.NewRecorder()
		a.dukpayWebhook(w, req)
		return w
	}
	if w := notify(incoming, true); w.Code != 400 {
		t.Fatal("tampered callback accepted", w.Code)
	}
	mismatch := incoming
	mismatch.OrderAmount = "1.250001"
	if w := notify(mismatch, false); w.Code != 503 {
		t.Fatal("mismatching payment accepted", w.Code)
	}
	for range 2 {
		if w := notify(incoming, false); w.Code != 200 {
			t.Fatal("payment callback failed", w.Code, w.Body.String())
		}
	}
	incoming.Status = "failed"
	if w := notify(incoming, false); w.Code != 200 {
		t.Fatal("late callback failed")
	}
	var status string
	var count int
	if e := a.db.QueryRow("SELECT status FROM orders WHERE id=$1", id).Scan(&status); e != nil || status != "completed" {
		t.Fatal("late failure reversed successful payment", e, status)
	}
	if e := a.db.QueryRow("SELECT status FROM dukpay_payments WHERE order_id=$1", id).Scan(&status); e != nil || status != "success" {
		t.Fatal("provider status reversed", e, status)
	}
	if e := a.db.QueryRow("SELECT count(*) FROM payment_api_deliveries WHERE order_id=$1", id).Scan(&count); e != nil || count != 1 {
		t.Fatal("callback queued incorrectly", e, count)
	}
	var webOrderID int64
	if e := a.db.QueryRow("INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,test_mode,payment_method) VALUES($1,'mock-web','DukPay web checkout',125,'usd','web','buyer@example.com',true,'dukpay') RETURNING id", token()).Scan(&webOrderID); e != nil {
		t.Fatal("create browser checkout order", e)
	}
	webBusiness := "GP" + strconv.FormatInt(webOrderID, 10)
	if _, e := a.db.Exec("INSERT INTO dukpay_payments(order_id,business_no,status) VALUES($1,$2,'init')", webOrderID, webBusiness); e != nil {
		t.Fatal("create browser DukPay state", e)
	}
	webPayment := dukPayOrderData{OrderNo: "mock-web-provider", BusinessNo: webBusiness, Status: "success", Currency: "USD", OrderAmount: "1.25"}
	if e := a.applyDukPayStatus(context.Background(), webPayment, true); e != nil {
		t.Fatal("apply browser checkout payment", e)
	}
	var webDeliveries int
	if e := a.db.QueryRow("SELECT count(*) FROM deliveries WHERE order_id=$1 AND destination='middleware'", webOrderID).Scan(&webDeliveries); e != nil || webDeliveries != 1 {
		t.Fatal("browser payment was not queued for middleware delivery", e, webDeliveries)
	}
}

func testDukPayHostedAPI(t *testing.T, a *app, cfg dukPayConfig, platform *rsa.PrivateKey) {
	t.Helper()
	oldGeo := paymentGeoClient
	paymentGeoClient = &http.Client{Transport: refundTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true,"country_code":"US"}`))}, nil
	})}
	defer func() { paymentGeoClient = oldGeo }()

	reverse := dukPayConfig{SecretID: cfg.SecretID, MerchantPrivate: platform, PlatformPublic: &cfg.MerchantPrivate.PublicKey}
	providerCalls := 0
	oldClient := a.hc
	a.hc = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != dukPayTestEndpoint || r.Header.Get("X-DUKPAY-API") != "orderCreateV2" {
			t.Fatalf("unexpected DukPay request %s %s", r.Method, r.URL)
		}
		providerCalls++
		requestKey := r.Header.Get("X-DUKPAY-REQ-KEY")
		timestamp := r.Header.Get("X-DUKPAY-TIMESTAMP")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var envelope dukPayEnvelope
		if json.Unmarshal(body, &envelope) != nil {
			t.Fatal("invalid DukPay request envelope")
		}
		plain, err := dukPayDecrypt(reverse, requestKey, "orderCreateV2", envelope)
		if err != nil {
			t.Fatal("DukPay request could not be decrypted", err)
		}
		var orderRequest struct {
			BusinessNo, Currency, OrderAmount, PaymentMethod string
		}
		if json.Unmarshal(plain, &orderRequest) != nil || orderRequest.Currency != "RUB" || orderRequest.OrderAmount != "100.00" || orderRequest.PaymentMethod != "SBER_PAY" {
			t.Fatalf("unexpected DukPay order request: %s", plain)
		}
		providerResponse := []byte(`{"orderNo":"mock-` + orderRequest.BusinessNo + `","businessNo":"` + orderRequest.BusinessNo + `","currency":"RUB","orderAmount":"100.00","status":"init","channelAttrs":{"checkoutUrl":"https://pay.dukpay.test/checkout/api-direct"}}`)
		_, encrypted, err := a.dukPayEncrypt(reverse, requestKey, "orderCreateV2", providerResponse)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]any{"code": 0, "data": json.RawMessage(encrypted)})
		headers := make(http.Header)
		headers.Set("X-DUKPAY-RESP-SIGN", dukPayTestSign(t, platform, cfg.SecretID, requestKey, timestamp, "orderCreateV2", raw))
		return &http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})}
	defer func() { a.hc = oldClient }()

	body := `{"request_id":"dukpay-direct-api-order","product":"VPN Plan","product_code":"vpn-plan","email":"dukpay-api@example.com","amount":"100.00","currency":"RUB","region":"US","client_ip":"8.8.8.8"}`
	create := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payments/dukpay", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), paymentAPIClientContext{}, paymentAPIClient{ID: "api-test-a"}))
		w := httptest.NewRecorder()
		createPaymentAPIForProvider("dukpay")(a, w, req)
		return w
	}
	first := create()
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"payment_method":"dukpay"`) || !strings.Contains(first.Body.String(), `"region":"US"`) || providerCalls != 0 {
		t.Fatalf("DukPay did not reserve an order: %d %s", first.Code, first.Body.String())
	}
	var response struct {
		Data struct {
			ID  int64  `json:"id"`
			URL string `json:"payment_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &response); err != nil || response.Data.ID == 0 || !strings.HasPrefix(response.Data.URL, a.base+"/pay/?key=") {
		t.Fatalf("expected hosted checkout: %s %v", first.Body.String(), err)
	}
	key := strings.TrimPrefix(response.Data.URL, a.base+"/pay/?key=")
	query := func() *httptest.ResponseRecorder {
		id := strconv.FormatInt(response.Data.ID, 10)
		request := httptest.NewRequest(http.MethodGet, "/api/v1/payments/"+id, nil)
		request.SetPathValue("id", id)
		request = request.WithContext(context.WithValue(request.Context(), paymentAPIClientContext{}, paymentAPIClient{ID: "api-test-a"}))
		w := httptest.NewRecorder()
		a.getPaymentAPI(w, request)
		return w
	}
	if w := query(); w.Code != http.StatusOK || w.Body.String() != first.Body.String() {
		t.Fatalf("query did not return hosted checkout: %d %s", w.Code, w.Body.String())
	}
	page := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.hostedAPIPayment(w, httptest.NewRequest(http.MethodGet, response.Data.URL, nil))
		return w
	}
	w := page()
	for _, code := range []string{"SBER_PAY", "YOOMONEY", "BANK_CARD"} {
		if !strings.Contains(w.Body.String(), `value="`+code+`"`) {
			t.Errorf("checkout missing %s", code)
		}
	}
	for _, code := range []string{"SBP", "TINKOFF_PAY", "DCB"} {
		if strings.Contains(w.Body.String(), `value="`+code+`"`) {
			t.Errorf("checkout unexpectedly includes %s", code)
		}
	}
	if w.Code != http.StatusOK || providerCalls != 0 {
		t.Fatalf("showing checkout called provider: %d calls=%d", w.Code, providerCalls)
	}
	start := func(channel string) *httptest.ResponseRecorder {
		form := "key=" + key + "&dukpay_channel=" + channel
		req := httptest.NewRequest(http.MethodPost, "/api/payment-order", strings.NewReader(form))
		req.Header.Set("Origin", a.base)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		a.startHostedAPIPayment(w, req)
		return w
	}
	if w = start("INVALID"); w.Code != http.StatusBadRequest || providerCalls != 0 {
		t.Fatalf("invalid method created provider checkout: %d", w.Code)
	}
	const providerURL = "https://pay.dukpay.test/checkout/api-direct"
	for range 2 {
		if w = start("SBER_PAY"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), providerURL) || providerCalls != 1 {
			t.Fatalf("payment did not reuse checkout: %d calls=%d %s", w.Code, providerCalls, w.Body.String())
		}
	}
	if w = start("YOOMONEY"); w.Code != http.StatusConflict || providerCalls != 1 {
		t.Fatalf("changing method created a second checkout: %d", w.Code)
	}
	for _, removed := range []string{"SBP", "TINKOFF_PAY", "DCB"} {
		if w = start(removed); w.Code != http.StatusBadRequest || providerCalls != 1 {
			t.Errorf("removed DukPay method %s was accepted: %d calls=%d", removed, w.Code, providerCalls)
		}
	}
	if w = page(); w.Code != http.StatusSeeOther || w.Header().Get("Location") != providerURL {
		t.Fatalf("reopening checkout did not resume selected provider: %d", w.Code)
	}
	if w = create(); w.Code != http.StatusOK || w.Body.String() != first.Body.String() || providerCalls != 1 {
		t.Fatalf("retry created a different order: %d calls=%d %s", w.Code, providerCalls, w.Body.String())
	}
	if _, err := a.db.Exec("UPDATE orders SET provider_url=$2 WHERE id=$1", response.Data.ID, providerURL); err != nil {
		t.Fatal(err)
	}
	for _, result := range []*httptest.ResponseRecorder{create(), query()} {
		if result.Code != http.StatusOK || !strings.Contains(result.Body.String(), providerURL) {
			t.Fatalf("existing direct checkout stopped working: %d %s", result.Code, result.Body.String())
		}
	}
	directBody := strings.Replace(body, "dukpay-direct-api-order", "dukpay-sbp-direct-qa", 1)
	callDirect := func(channel string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payments/dukpay/"+channel, strings.NewReader(directBody))
		req.SetPathValue("channel", channel)
		req = req.WithContext(context.WithValue(req.Context(), paymentAPIClientContext{}, paymentAPIClient{ID: "api-test-a"}))
		w := httptest.NewRecorder()
		createPaymentAPIForProvider("dukpay")(a, w, req)
		return w
	}
	for range 2 {
		if w := callDirect("sberpay"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"payment_url":"`+providerURL+`"`) || providerCalls != 2 {
			t.Fatalf("DukPay direct route did not reuse its provider checkout: %d, calls=%d, %s", w.Code, providerCalls, w.Body.String())
		}
	}
	if w := callDirect("yoomoney"); w.Code != http.StatusConflict || providerCalls != 2 {
		t.Fatalf("DukPay direct route reused a request ID for a new channel: %d", w.Code)
	}
	for _, removed := range []string{"sbp", "tinkoff-pay", "dcb"} {
		if w := callDirect(removed); w.Code != http.StatusNotFound || providerCalls != 2 {
			t.Errorf("removed direct channel %s was accepted: %d calls=%d", removed, w.Code, providerCalls)
		}
	}
}

func TestDukPayChannelRUBLimits(t *testing.T) {
	for _, channel := range dukPayChannels {
		if channel.allows(order{Currency: "rub", Amount: channel.MinRUB*100 - 1}) ||
			!channel.allows(order{Currency: "rub", Amount: channel.MinRUB * 100}) ||
			!channel.allows(order{Currency: "rub", Amount: channel.MaxRUB * 100}) ||
			channel.allows(order{Currency: "rub", Amount: channel.MaxRUB*100 + 1}) {
			t.Errorf("%s did not enforce RUB limits", channel.Code)
		}
	}
}
