package main

import (
	"bytes"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestFirstSubscriptionDiscountAndRenewal(t *testing.T) {
	for _, tc := range []struct {
		price    int64
		percent  int
		expected int64
	}{{299, 30, 209}, {899, 30, 629}, {299, 0, 299}, {899, 40, 539}, {299, 50, 149}, {699, 0, 699}} {
		if got := firstPaymentAmount(tc.price, tc.percent); got != tc.expected {
			t.Fatalf("%d/%d: got %d want %d", tc.price, tc.percent, got, tc.expected)
		}
		o := order{Amount: tc.expected, RecurringAmount: tc.price, FirstDiscount: tc.percent, Period: "month", Currency: "usd"}
		if !invoiceAmountMatches(o, stripeInvoice{AmountPaid: tc.expected, Currency: "usd"}, true) {
			t.Fatal("rejected correct introductory invoice")
		}
		if !invoiceAmountMatches(o, stripeInvoice{AmountPaid: tc.price, Currency: "usd"}, false) {
			t.Fatal("rejected full-price renewal")
		}
		if tc.percent > 0 && invoiceAmountMatches(o, stripeInvoice{AmountPaid: tc.expected, Currency: "usd"}, false) {
			t.Fatal("accepted repeated introductory discount on renewal")
		}
		if invoiceAmountMatches(o, stripeInvoice{AmountPaid: tc.price, Currency: "eur"}, false) {
			t.Fatal("accepted wrong invoice currency")
		}
	}
	if renewalAmount(order{Amount: 699}) != 699 {
		t.Fatal("legacy order amount changed")
	}
}

func TestShadowGoCheckoutOffers(t *testing.T) {
	p := product{Name: "ShadowGoVPN-VIP-Week", Slug: "shadowgovpn-vip-week", Amount: 299, Currency: "usd", Plans: []plan{{Scheme: "weekly", Period: "week", Interval: 1, Amount: 299, FirstDiscount: 30}}}
	d := checkoutDisplay(p, true, "")
	if d["Amount"] != int64(209) || d["Regular"] != int64(299) || d["Discount"] != 30 {
		t.Fatal(d)
	}
	if checkoutDisplay(p, false, "")["HasOffer"] != false {
		t.Fatal("discount applied to single purchase")
	}
	var out bytes.Buffer
	data := map[string]any{"Product": p, "Source": "app", "Subscribe": true, "Ready": true, "Scheme": "", "Key": strings.Repeat("a", 48)}
	if err := newTemplates().ExecuteTemplate(&out, "checkout", data); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"Google Play", "jump.hokoapp.goxfreevpn", "USD 2.09", "USD 2.99", "shadowgo-theme", "/assets/shadowgo-checkout.css", "/assets/shadowgo-checkout.jpg", `data-discount="30"`, `data-amount="299"`, `data-discount-percent>30`} {
		if !strings.Contains(out.String(), v) {
			t.Fatalf("missing %s", v)
		}
	}
	if strings.Contains(out.String(), `id="email"`) {
		t.Fatal("app checkout requires email")
	}
	if strings.Contains(out.String(), `class="shield-art"`) {
		t.Fatal("ShadowGoVPN rendered the default illustration")
	}

	out.Reset()
	o := order{Name: p.Name, Slug: p.Slug, Amount: 209, Currency: "usd", Status: "completed"}
	if err := newTemplates().ExecuteTemplate(&out, "receipt", map[string]any{"Order": o}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "shadowgo-theme") || !strings.Contains(out.String(), "USD 2.09") {
		t.Fatal("ShadowGoVPN receipt is missing the theme or amount")
	}
}

func TestAdminPaymentTimes(t *testing.T) {
	utc := time.Date(2026, 12, 2, 0, 1, 2, 0, time.UTC)
	if adminTime(utc) != "2026-12-02 08:01:02" || adminTime(sql.NullTime{Time: utc, Valid: true}) != "2026-12-02 08:01:02" {
		t.Fatal("wrong admin timezone")
	}
	if adminTime(sql.NullTime{}) != "—" || adminTime(time.Time{}) != "—" {
		t.Fatal("missing timestamp was fabricated")
	}
	var out bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&out, "admin", map[string]any{"View": "orders", "Pager": pagination{Page: 1, Pages: 1}, "Orders": []order{{ID: 42, CreatedAt: utc, PaidAt: sql.NullTime{Time: utc, Valid: true}}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "付款时间") || strings.Count(out.String(), "2026-12-02 08:01:02") != 2 {
		t.Fatal("order time columns missing")
	}
}
