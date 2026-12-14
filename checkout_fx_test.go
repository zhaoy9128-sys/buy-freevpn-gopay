package main

import (
	"strings"
	"testing"
	"time"
)

func TestCheckoutRUBQuote(t *testing.T) {
	t.Setenv("GOPAY_SETTINGS_KEY", strings.Repeat("01", 32))
	now := time.Date(2026, 12, 14, 4, 0, 0, 0, time.UTC)
	xml := `<?xml version="1.0" encoding="windows-1251"?><ValCurs Date="12.12.2026"><Valute><CharCode>USD</CharCode><Nominal>1</Nominal><Value>81,2345</Value></Valute></ValCurs>`
	rate, err := readUSDToRUB(strings.NewReader(xml), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readUSDToRUB(strings.NewReader(xml), now.AddDate(0, 0, 8)); err == nil {
		t.Fatal("accepted stale daily rate")
	}
	amount, err := rubMinorUnits(699, rate)
	if err != nil || amount != 56783 {
		t.Fatalf("expected 567.83 RUB, got %d minor units, %v", amount, err)
	}
	p := product{ID: 42, Amount: 699, Currency: "usd"}
	quote, err := newCheckoutRUBQuote("checkout-key", p, false, amount, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := checkoutRUBAmount(quote, "checkout-key", p, false, now.Add(time.Minute)); got != amount || err != nil {
		t.Fatalf("valid quote: amount=%d, error=%v", got, err)
	}
	if _, err := checkoutRUBAmount(quote, "checkout-key", p, false, now.Add(30*time.Minute)); err == nil {
		t.Fatal("accepted expired quote")
	}
	if _, err := checkoutRUBAmount(quote, "another-key", p, false, now); err == nil {
		t.Fatal("accepted quote from another checkout")
	}
	if _, err := checkoutRUBAmount(quote, "checkout-key", p, true, now); err == nil {
		t.Fatal("accepted live quote in sandbox")
	}
	p.Amount++
	if _, err := checkoutRUBAmount(quote, "checkout-key", p, false, now); err == nil {
		t.Fatal("accepted quote after the product price changed")
	}
}
