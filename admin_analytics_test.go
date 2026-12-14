package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOverviewFiltersUseShanghaiDayBoundariesAndSeparateModes(t *testing.T) {
	now := time.Date(2026, 12, 7, 17, 30, 0, 0, time.UTC)
	f := overviewFilter(url.Values{}, false, now)
	if f.Mode != "live" || f.Days != 30 || f.Currency != "usd" || f.End.Format(time.RFC3339) != "2026-12-09T00:00:00+08:00" || f.End.Sub(f.Start) != 30*24*time.Hour {
		t.Fatalf("incorrect default finance scope: %+v", f)
	}
	f = overviewFilter(url.Values{"mode": {"live"}, "days": {"90"}, "currency": {"EUR"}}, true, now)
	if f.Mode != "test" || f.Days != 90 || f.Currency != "eur" {
		t.Fatalf("sandbox route mixed finance scopes: %+v", f)
	}
	f = overviewFilter(url.Values{"currency": {"RUB"}}, false, now)
	if f.Currency != "rub" {
		t.Fatalf("RUB checkout orders were omitted from their currency scope: %+v", f)
	}
	f = overviewFilter(url.Values{"mode": {"unknown"}, "days": {"99999"}, "currency": {"invalid"}}, false, now)
	if f.Mode != "live" || f.Days != 30 || f.Currency != "usd" {
		t.Fatalf("invalid filters were accepted: %+v", f)
	}
}

func TestOverviewMoneyIncludesNegativeNetIncome(t *testing.T) {
	for value, expected := range map[int64]string{0: "0.00", 699: "6.99", -1: "−0.01", -10001: "−100.01", 123456789: "1,234,567.89"} {
		if got := adminMoney(value); got != expected {
			t.Fatalf("amount %d rendered %q, want %q", value, got, expected)
		}
	}
}

func TestOverviewTemplateRendersDataAndEscapesProductNames(t *testing.T) {
	d := overviewData{
		Gross: 699, Refunds: 1000, Net: -301, Paid: 1, Active: 1,
		Filters:    overviewFilter(url.Values{"mode": {"test"}}, false, time.Now()),
		Currencies: []string{"usd"},
		Top:        []overviewProduct{{Name: `<script>alert(1)</script>`, Amount: 699, Count: 1}},
		Recent:     []overviewOrder{{ID: 123, Name: "Test product", Amount: 699, Status: "completed"}},
	}
	chart, _ := json.Marshal(map[string]any{"Daily": []overviewPoint{{Date: "12-07", Gross: 699, Count: 1}}, "Mix": []overviewGroup{}, "Currency": "USD"})
	d.ChartJSON = string(chart)
	var output bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&output, "admin", map[string]any{"View": "overview", "Overview": d}); err != nil {
		t.Fatal(err)
	}
	body := output.String()
	for _, required := range []string{"收入趋势", "付款构成", "商品收入排行", "中台推送", "沙盒模拟数据", "−3.01", "data-overview=", "console-v12.css", "console-v15.js", "console-nav"} {
		if !strings.Contains(body, required) {
			t.Fatalf("overview omitted %q", required)
		}
	}
	if strings.Contains(body, `<script>alert(1)</script>`) {
		t.Fatal("product name was interpreted as markup")
	}
}
