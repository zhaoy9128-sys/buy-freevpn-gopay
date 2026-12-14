package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutBrandAndBillingSummary(t *testing.T) {
	p := product{Name: "NexrayVPN-SVIP-Year", Slug: "nexrayvpn-svip-year", Currency: "usd", Amount: 4999, Plans: []plan{{Scheme: "annual", Period: "year", Interval: 1, Amount: 4999}, {Scheme: "quarter", Period: "month", Interval: 3, Amount: 1699}}}
	d := checkoutDisplay(p, true, "quarter")
	if d["Brand"] != "Nexray VPN" || d["Amount"] != int64(1699) || d["Cycle"] != "Every 3 months" {
		t.Fatal(d)
	}
	if checkoutDisplay(p, true, "")["Selected"] != false {
		t.Fatal("unselected plan showed a payable amount")
	}
	if checkoutDisplay(p, false, "")["Amount"] != int64(4999) {
		t.Fatal("one-time amount changed")
	}
	if checkoutBrand("BBVPNBox-VIP-Month") != "BBVPNBox" {
		t.Fatal("brand was hardcoded")
	}
}

func TestCheckoutDukPayChannelParsing(t *testing.T) {
	for _, test := range []struct {
		method string
		code   string
	}{
		{"dukpay/yoomoney", "YOOMONEY"},
		{"dukpay/bank-card", "BANK_CARD"},
		{"dukpay/sberpay", "SBER_PAY"},
	} {
		channel, ok := checkoutDukPayChannel(test.method)
		if !ok || channel.Code != test.code {
			t.Fatalf("checkoutDukPayChannel(%q) = %q, %t", test.method, channel.Code, ok)
		}
	}
	for _, method := range []string{"stripe", "nspk", "dukpay/sbp", "dukpay/"} {
		if _, ok := checkoutDukPayChannel(method); ok {
			t.Fatalf("unexpected DukPay channel accepted for %q", method)
		}
	}
}

func TestYooMoneyRequiresRubles(t *testing.T) {
	yooMoney, ok := checkoutDukPayChannel("dukpay/yoomoney")
	if !ok {
		t.Fatal("YooMoney channel missing")
	}
	if !yooMoney.allows(order{Currency: "rub", Amount: 10000}) {
		t.Fatal("YooMoney rejected the supported 100 RUB amount")
	}
	if yooMoney.allows(order{Currency: "usd", Amount: 699}) {
		t.Fatal("YooMoney accepted a USD order")
	}
}

func TestCheckoutTemplatesKeepPurchaseContext(t *testing.T) {
	image := "https://buy.freevpn.fyi/wp-content/uploads/2026/11/imageye___-_imgi_1_app-icon.png"
	p := product{Name: "NexrayVPN-SVIP-Year", Slug: "nexrayvpn-svip-year", Image: image, Currency: "usd", Amount: 4999, Plans: []plan{{Scheme: "annual", Period: "year", Interval: 1, Amount: 4999}}}
	for _, source := range []string{"web", "app"} {
		for _, subscribe := range []bool{false, true} {
			data := map[string]any{"Product": p, "Source": source, "Subscribe": subscribe, "Scheme": "", "Ready": true, "StripeReady": true, "DukPayReady": true, "DukPayYooMoneyReady": true, "RUBAmount": int64(399920), "RUBQuote": "quote-test", "NSPKReady": true, "PaymentMethod": "stripe", "DukPayChannel": "", "Email": "buyer@example.com", "UserID": "buyer-reference", "Device": "device-test", "Key": strings.Repeat("a", 48), "Origin": "https://xxvpn.co", "CheckoutID": "checkout-reference"}
			var out bytes.Buffer
			if err := newTemplates().ExecuteTemplate(&out, "checkout", data); err != nil {
				t.Fatal(err)
			}
			html := out.String()
			for _, v := range []string{p.Name, p.Slug, image, `name="userid" value="buyer-reference"`, `name="return_origin" value="https://xxvpn.co"`, `data-price>USD 49.99`, `data-button-label`, `Order summary`} {
				if !strings.Contains(html, v) {
					t.Fatalf("missing %s", v)
				}
			}
			if strings.Contains(html, `id="email"`) != (source == "web") {
				t.Fatal("incorrect buyer email field")
			}
			if strings.Contains(html, `name="scheme_id"`) != subscribe {
				t.Fatal("incorrect subscription control")
			}
			if !subscribe {
				if !strings.Contains(html, `data-yoomoney-price="RUB 3999.20"`) || !strings.Contains(html, `name="rub_quote" value="quote-test"`) {
					t.Fatal("YooMoney quote missing")
				}
				for _, hiddenMethod := range []string{`value="nspk"`, `value="dukpay/bank-card"`, `value="dukpay/sberpay"`} {
					if strings.Contains(html, hiddenMethod) {
						t.Fatalf("payment method %s was exposed on the new checkout", hiddenMethod)
					}
				}
				for _, method := range []string{"stripe", "dukpay/yoomoney"} {
					if !strings.Contains(html, `value="`+method+`"`) {
						t.Fatalf("direct payment method %q missing from checkout", method)
					}
				}
				for _, icon := range []string{"data-payment-icon-stripe", "data-payment-icon-yoomoney"} {
					if !strings.Contains(html, icon) {
						t.Fatalf("checkout method icon %q missing", icon)
					}
				}
			}
			if strings.Contains(html, "Choose from the available payment methods on the next step.") {
				t.Fatal("outdated next-step payment instructions rendered")
			}
			if subscribe && !strings.Contains(html, "Automatic renewal:") {
				t.Fatal("renewal disclosure missing")
			}
			if dir := os.Getenv("GOPAY_RENDER_DIR"); dir != "" {
				os.MkdirAll(filepath.Join(dir, "assets"), 0755)
				name := source + "-single"
				if subscribe {
					name = source + "-subscription"
				}
				os.WriteFile(filepath.Join(dir, name+".html"), out.Bytes(), 0644)
				os.WriteFile(filepath.Join(dir, "assets/ui-v4.css"), []byte(css), 0644)
				os.WriteFile(filepath.Join(dir, "assets/ui-v4.js"), []byte(js), 0644)
			}
		}
	}
	legacy := map[string]any{"Product": p, "Source": "web", "Subscribe": false, "Scheme": "", "Ready": true, "StripeReady": true, "DukPayReady": false, "DukPayYooMoneyReady": false, "DukPayBankCardReady": false, "DukPaySberPayReady": false, "NSPKReady": true, "PaymentMethod": "nspk", "DukPayChannel": "", "Email": "buyer@example.com", "UserID": "", "Device": "", "Origin": "", "CheckoutID": "", "Key": strings.Repeat("a", 48)}
	var legacyOut bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&legacyOut, "checkout", legacy); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(legacyOut.String(), `type="hidden" name="payment_method" value="nspk"`) || strings.Contains(legacyOut.String(), `value="nspk">QR NSPK`) {
		t.Fatal("legacy NSPK checkout link is not preserved without exposing a new option")
	}

	for _, status := range []string{"pending", "failed", "completed"} {
		var out bytes.Buffer
		data := map[string]any{"Order": order{Name: p.Name, Slug: p.Slug, Image: image, Currency: "usd", Amount: 4999, ID: 10000000, Status: status, Email: "buyer@example.com", Method: "dukpay"}, "Origin": "https://xxvpn.co"}
		if err := newTemplates().ExecuteTemplate(&out, "receipt", data); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "Secure payment powered by <strong>YooMoney</strong>") != true {
			t.Fatal("receipt exposed internal payment processor or omitted customer payment method")
		}
		if strings.Contains(out.String(), "DukPay") {
			t.Fatal("receipt exposed internal processor name")
		}
		if strings.Contains(out.String(), "You're all set.") != (status == "completed") {
			t.Fatal("unpaid order displayed success")
		}
		if strings.Contains(out.String(), `class="primary return-link"`) != (status == "completed") {
			t.Fatal("unpaid order displayed return link")
		}
		if dir := os.Getenv("GOPAY_RENDER_DIR"); dir != "" {
			os.WriteFile(filepath.Join(dir, "receipt-"+status+".html"), out.Bytes(), 0644)
		}
	}
}
