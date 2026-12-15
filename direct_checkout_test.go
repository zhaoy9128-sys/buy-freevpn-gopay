package main

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDirectProductLinks(t *testing.T) {
	p := product{ID: 45, Slug: "shadowgo-pro", Currency: "usd", Amount: 499, Active: true, OneTime: true, Plans: []plan{{Scheme: "month_3", Period: "month", Interval: 3, Active: true, Amount: 1347}, {Scheme: "year_1", Period: "year", Interval: 1, Active: true, Amount: 4790}}}
	for _, pl := range []*plan{nil, &p.Plans[0], &p.Plans[1]} {
		for _, method := range []string{"stripe", "yoomoney"} {
			web, _ := catalogPaymentLinks("https://buy.freevpn.fyi", p, pl, method)
			for _, link := range []string{web} {
				u, err := url.Parse(strings.ReplaceAll(link, "{email}", "user%2Bx%40example.com"))
				if err != nil {
					t.Fatal(err)
				}
				q := u.Query()
				v, err := directInputs(q, p, "web", "")
				if err != nil {
					t.Fatal(link, err)
				}
				expected := p.Amount
				if pl != nil {
					expected = pl.Amount
					if v.Get("scheme_id") != pl.Scheme || v.Get("subscribe") != "1" {
						t.Fatal(link)
					}
				}
				if !validLinkPrice(v, expected, p.Currency) || !strings.HasSuffix(v.Get("payment_method"), method) {
					t.Fatal(link)
				}
				if strings.Contains(link, "source=") || v.Get("source") != "web" || v.Get("payment_method") != map[string]string{"stripe": "stripe", "yoomoney": "dukpay/yoomoney"}[method] {
					t.Fatal("link defaults or payment method were not normalized", link)
				}
				for _, field := range []string{"amount", "currency"} {
					bad := u.Query()
					bad.Set(field, "0.01")
					r := httptest.NewRequest("GET", "/checkout/?"+bad.Encode(), nil)
					w := httptest.NewRecorder()
					(&app{}).directCheckout(w, r, p, bad.Get("source"), bad.Get("device_id"))
					if w.Code != 400 || !strings.Contains(w.Body.String(), "price") {
						t.Fatal(w.Code, w.Body.String())
					}
				}
			}
		}
	}
	for _, raw := range []string{"email=user%40example.com&payment_method=unknown", "payment_method=stripe", "source=app&payment_method=yoomoney", "source=app&device_id=dev42&payment_method=stripe&subscribe=1", "source=app&device_id=dev42&payment_method=stripe&amount=1&amount=2"} {
		v, _ := url.ParseQuery(raw)
		if _, err := directInputs(v, p, v.Get("source"), v.Get("device_id")); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestAppDeviceEmailAlias(t *testing.T) {
	for _, test := range []struct {
		email string
		want  string
	}{
		{"device-123@apple.com", "device-123"},
		{"DEVICE-123@APPLE.COM", "device-123"},
		{"buyer@example.com", ""},
		{"invalid device@apple.com", ""},
	} {
		if got := appDeviceFromBillingEmail(test.email); got != test.want {
			t.Errorf("appDeviceFromBillingEmail(%q) = %q, want %q", test.email, got, test.want)
		}
	}
}
