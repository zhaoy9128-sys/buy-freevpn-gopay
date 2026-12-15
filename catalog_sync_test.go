package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCatalogPaymentLinksUseProductionSlugTemplates(t *testing.T) {
	p := product{Slug: "goxvpn-vip-week", Currency: "usd", Amount: 299, Active: true, OneTime: true}
	web, app := catalogPaymentLinks("https://buy.freevpn.fyi", p, nil, "stripe")
	if web != "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=web&email={email}&userid={userid}&subscribe=0&amount=2.99&currency=USD&payment_method=stripe" {
		t.Fatalf("unexpected web one-time link %q", web)
	}
	if app != "https://buy.freevpn.fyi/checkout/?product=goxvpn-vip-week&source=app&device_id={device_id}&subscribe=0&amount=2.99&currency=USD&payment_method=stripe" {
		t.Fatalf("unexpected app one-time link %q", app)
	}
	web, app = catalogPaymentLinks("https://buy.freevpn.fyi", p, &plan{Scheme: "month_1", Amount: 999, Period: "month", Interval: 1, Active: true, FirstDiscount: 30}, "yoomoney")
	if !strings.Contains(web, "subscribe=1&scheme_id=month_1") || !strings.Contains(app, "subscribe=1&scheme_id=month_1") {
		t.Fatal("subscription links did not include the plan scheme")
	}
	if !strings.Contains(web, "&fixed_price=1&amount=9.99&currency=USD&payment_method=yoomoney") {
		t.Fatal(web)
	}
	if strings.Contains(web, "/go-pay/") || strings.Contains(app, "/go-pay/") {
		t.Fatal("catalog links must use the production checkout path")
	}
	if web, app = catalogPaymentLinks("https://buy.freevpn.fyi", product{Slug: p.Slug, Active: false, OneTime: true}, nil, "stripe"); web != "" || app != "" {
		t.Fatal("inactive product exposed payment links")
	}
}

func TestCatalogPayloadIncludesPlansAliasesAndVersion(t *testing.T) {
	snapshot := catalogSyncSnapshot{
		Version:   7,
		UpdatedAt: time.Date(2026, 12, 3, 4, 5, 6, 0, time.UTC),
		Product: product{
			Slug: "goxvpn-vip-week", Name: "GOXVPN VIP", Image: "https://buy.freevpn.fyi/media/products/vip.jpg",
			Currency: "usd", Amount: 299, OneTime: true, Active: true,
			Plans: []plan{{Scheme: "week_1", Period: "week", Interval: 1, Amount: 299, Active: true, FirstDiscount: 30, ProductCode: "goxvpn-week-2.99"}},
		},
		Aliases: []string{"old-goxvpn-vip-week"},
	}
	body, err := json.Marshal(makeCatalogPayload("Buy VPN", "https://buy.freevpn.fyi", snapshot))
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err = json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["event"] != "woocommerce_product_upsert" || payload["catalog_version"] != float64(7) {
		t.Fatalf("unexpected catalog event/version: %s", body)
	}
	productData := payload["product"].(map[string]any)
	if productData["product_key"] != "goxvpn-vip-week" || productData["image_url"] != "https://buy.freevpn.fyi/media/products/vip.jpg" {
		t.Fatalf("catalog product fields missing: %s", body)
	}
	aliases := productData["aliases"].([]any)
	if len(aliases) != 1 || aliases[0] != "old-goxvpn-vip-week" {
		t.Fatalf("catalog aliases missing: %s", body)
	}
	for _, field := range []string{"test_payment_links", "payment_links"} {
		for _, links := range []map[string]any{productData[field].(map[string]any), productData["plans"].([]any)[0].(map[string]any)[field].(map[string]any)} {
			if len(links) != 4 {
				t.Fatal(links)
			}
			for name, v := range links {
				link := v.(string)
				if !strings.Contains(link, "amount=2.99&currency=USD") || strings.Contains(link, "/go-pay/") != (field == "test_payment_links") || strings.Contains(link, "payment_method=yoomoney") != strings.Contains(name, "yoomoney") {
					t.Fatal(field, name, link)
				}
			}
		}
	}
	plans := productData["plans"].([]any)
	if len(plans) != 1 || plans[0].(map[string]any)["first_payment_amount_minor"] != float64(209) || plans[0].(map[string]any)["scheme_id"] != "week_1" {
		t.Fatalf("catalog plan or introductory price is incorrect: %s", body)
	}
}

func TestCatalogPayloadPreservesSchemeForLegacyPlans(t *testing.T) {
	payload := makeCatalogPayload("Buy VPN", "https://buy.freevpn.fyi", catalogSyncSnapshot{
		Product: product{Slug: "existing-product", Active: true, Plans: []plan{{Scheme: "month_1", Period: "month", Interval: 1, Amount: 899, Active: true}}},
	})
	if got := payload.Product.Plans[0].SchemeID; got != "month_1" {
		t.Fatalf("legacy plan scheme = %q, want month_1", got)
	}
}

func TestCatalogSyncUsesV3AuthAndRequiresAck(t *testing.T) {
	t.Setenv("GOPAY_V3_APP_ID", "test-app")
	t.Setenv("GOPAY_V3_TOKEN", "test-token")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v3/application/woocommerce/product/sync" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-App-Id") != "test-app" || r.Header.Get("X-App-Token") != "test-token" {
			t.Error("catalog request did not use V3 authentication")
		}
		if r.Header.Get("Idempotency-Key") != "https://buy.freevpn.fyi/goxvpn-vip-week/7" {
			t.Errorf("unexpected idempotency key %q", r.Header.Get("Idempotency-Key"))
		}
		var payload catalogSyncPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode catalog payload: %v", err)
		} else if payload.Product.ProductKey != "goxvpn-vip-week" {
			t.Errorf("unexpected product key %q", payload.Product.ProductKey)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"processed":true,"product_key":"goxvpn-vip-week"}}`))
	}))
	defer server.Close()
	t.Setenv("GOPAY_V3_ORIGIN", server.URL)

	app := &app{base: "https://buy.freevpn.fyi", hc: server.Client()}
	snapshot := catalogSyncSnapshot{
		Version: 7, UpdatedAt: time.Now().UTC(),
		Product: product{Slug: "goxvpn-vip-week", Name: "GOXVPN VIP", Currency: "usd", Active: true, OneTime: true, Amount: 299},
	}
	result, err := app.sendCatalogSnapshot(context.Background(), snapshot)
	if err != nil {
		t.Fatalf("send product catalog: %v", err)
	}
	if result != "confirmed product goxvpn-vip-week" {
		t.Fatalf("unexpected confirmation %q", result)
	}
}
