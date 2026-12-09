package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestNSPKSignatureAndAmounts(t *testing.T) {
	var n nspkNotification
	if err := json.Unmarshal([]byte(`{"token":"tok","type":"pay","status":"approved","extraReturnParam":"gopay:123","orderNumber":"123","amount":"299","currency":"USD","gatewayAmount":25000,"gatewayCurrency":"RUB"}`), &n); err != nil {
		t.Fatal(err)
	}
	// Independently specified length-prefixed bytes, per merchant manual.
	sum := md5.Sum([]byte("3tok3pay8approved9gopay:123312332993USD5250003RUBtest-secret"))
	n.Signature = hex.EncodeToString(sum[:])
	if !validNSPKSignature(n, "test-secret") {
		t.Fatal("valid provider signature rejected")
	}
	n.Status = "pending"
	if validNSPKSignature(n, "test-secret") {
		t.Fatal("tampered status accepted")
	}
	if validNSPKSignature(n, "") {
		t.Fatal("missing merchant key accepted")
	}
	for _, raw := range []string{"http://business.cixsdpxj.info/pay", "https://business.cixsdpxj.info.evil.invalid/pay", "https://u@business.cixsdpxj.info/pay", "https://business.cixsdpxj.info:8080/pay"} {
		if nspkURL(raw, true) {
			t.Fatal("unsafe processing URL accepted", raw)
		}
	}
	a := app{}
	w := httptest.NewRecorder()
	a.nspkWebhook(w, httptest.NewRequest("POST", "/nspk/webhook", strings.NewReader(`{"status":"approved"}`)))
	if w.Code == 200 {
		t.Fatal("unsigned callback acknowledged")
	}
}

func TestNSPKGatewayVisibility(t *testing.T) {
	t.Setenv("GOPAY_NSPK_KEY", "test-only-key")
	t.Setenv("GOPAY_NSPK_ENABLED", "1")
	for _, test := range []struct {
		prefix, key string
		want        bool
	}{{"", "sk_live_fake", true}, {"", "sk_test_fake", false}, {"/go-pay", "sk_live_fake", false}} {
		a := app{prefix: test.prefix, stripeKey: test.key}
		if a.nspkReady() != test.want {
			t.Fatal("unexpected live gateway visibility", test.prefix, test.key)
		}
	}
}

func testNSPKDatabaseLifecycle(t *testing.T, a *app) {
	t.Helper()
	ctx := context.Background()
	var productID int64
	if err := a.db.QueryRow("SELECT id FROM products WHERE slug='policy-test'").Scan(&productID); err != nil {
		t.Fatal(err)
	}
	var id int64
	err := a.db.QueryRow(`INSERT INTO orders(checkout_key,product_id,product_slug,product_name,amount,currency,source,email,test_mode,payment_method) VALUES($1,$2,'policy-test','NSPK lifecycle test',299,'usd','web','nspk-test@example.com',false,'nspk') RETURNING id`, token(), productID).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	providerToken := "nspk-test-" + token()
	if _, err = a.db.Exec("INSERT INTO nspk_payments(order_id,token,state) VALUES($1,$2,'pending')", id, providerToken); err != nil {
		t.Fatal(err)
	}
	payment := nspkPayment{Token: providerToken, Status: "approved", Currency: "USD", Amount: json.Number("299"), OrderNumber: strconv.FormatInt(id, 10), Extra: "gopay:" + strconv.FormatInt(id, 10)}
	for _, bad := range []string{"amount", "currency", "token", "order", "metadata"} {
		p := payment
		switch bad {
		case "amount":
			p.Amount = "1"
		case "currency":
			p.Currency = "RUB"
		case "token":
			p.Token = "wrong"
		case "order":
			p.OrderNumber = "wrong"
		case "metadata":
			p.Extra = "wrong"
		}
		if err = a.applyNSPK(ctx, id, providerToken, p); err == nil {
			t.Fatal("mismatched payment accepted", bad)
		}
	}
	pending := payment
	pending.Status = "pending"
	if err = a.applyNSPK(ctx, id, providerToken, pending); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = a.db.QueryRow("SELECT count(*) FROM deliveries WHERE order_id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal("pending payment created deliveries", err, count)
	}
	for range 2 {
		if err = a.applyNSPK(ctx, id, providerToken, payment); err != nil {
			t.Fatal(err)
		}
	}
	o, err := scanOrder(a.db.QueryRow("SELECT "+orderFields+" FROM orders WHERE id=$1", id))
	if err != nil || o.Status != "completed" || o.Method != "nspk" || o.Payment != "nspk_"+providerToken {
		t.Fatal("payment not recorded correctly", err)
	}
	if err = a.db.QueryRow("SELECT count(*) FROM deliveries WHERE order_id=$1 AND destination='middleware'", id).Scan(&count); err != nil || count != 1 {
		t.Fatal("idempotent middleware delivery failed", err, count)
	}
	if _, err = a.refundOrder(ctx, strconv.FormatInt(id, 10)); err == nil {
		t.Fatal("QR NSPK incorrectly offered Stripe refund")
	}
	// A forged/unsigned callback must not get as far as a provider request.
	t.Setenv("GOPAY_NSPK_KEY", "test-only-key")
	w := httptest.NewRecorder()
	a.nspkWebhook(w, httptest.NewRequest(http.MethodPost, "/nspk/webhook", strings.NewReader(`{"type":"pay","token":"`+providerToken+`","status":"approved"}`)))
	if w.Code != 400 {
		t.Fatal("unsigned webhook not rejected", w.Code)
	}
}
