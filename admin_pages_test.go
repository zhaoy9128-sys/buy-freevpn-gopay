package main

import (
	"bytes"
	"database/sql"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAdminViewsRenderOneSection(t *testing.T) {
	tmpl := newTemplates()
	for _, view := range []string{"overview", "orders", "products", "subscriptions", "deliveries", "payment_logs", "api_clients"} {
		t.Run(view, func(t *testing.T) {
			data := map[string]any{
				"View": view, "Prefix": "", "AdminUser": "manager@example.com",
				"Pager":    pagination{Page: 1, Pages: 1, Size: 10},
				"PageSize": 10, "Return": "/admin/?view=" + view,
			}
			var out bytes.Buffer
			if err := tmpl.ExecuteTemplate(&out, "admin", data); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(out.String(), "<section "); n != 1 {
				t.Fatalf("rendered %d sections", n)
			}
			sectionID := view
			if view == "payment_logs" {
				sectionID = "payment-logs"
			}
			if !strings.Contains(out.String(), `id="`+sectionID+`"`) {
				t.Fatal("wrong section")
			}
			if !strings.Contains(out.String(), `aria-current="page"`) {
				t.Fatal("missing current navigation")
			}
		})
	}
}

func TestProductEditorKeepsIDAndAllowsSlug(t *testing.T) {
	data := map[string]any{"View": "products", "Editor": true, "Return": "/admin/?page=2&q=plan&view=products",
		"EditProduct": product{ID: 123, Slug: "existing-plan", Name: "Plan", Currency: "usd", Amount: 699,
			Plans: []plan{{Scheme: "month", Period: "month", Interval: 1, Amount: 699, Active: false, ProductCode: "plan-code-699"}}}}
	var out bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	if !strings.Contains(body, `name="id" value="123"`) {
		t.Fatal("missing stable product ID")
	}
	index := strings.Index(body, `name="slug"`)
	if index < 0 {
		t.Fatal("missing slug")
	}
	input := body[index : index+strings.Index(body[index:], ">")]
	if strings.Contains(input, "readonly") {
		t.Fatal("slug is read only")
	}
	if !strings.Contains(body, `value="month" readonly`) {
		t.Fatal("existing plan not rendered")
	}
	if !strings.Contains(body, `name="product_code" value="plan-code-699"`) {
		t.Fatal("plan product code not rendered")
	}
	if strings.Contains(body, `name="active" value="1" type="checkbox" checked`) {
		t.Fatal("inactive plan unexpectedly enabled")
	}
}

func TestProductListRendersEveryProductAndPagination(t *testing.T) {
	data := map[string]any{
		"View": "products", "Prefix": "", "AdminUser": "manager@example.com",
		"Products": []product{
			{ID: 1326, Slug: "shadowgovpn-vip-month", Name: "ShadowGoVPN-VIP-Month", Currency: "usd", Amount: 899, Active: true, HasSubscription: true, OneTime: true, SyncStatus: "failed", SyncResult: "catalog notification HTTP 503", SyncAttempts: 8, SyncVersion: 3},
			{ID: 1325, Slug: "shadowgovpn-vip-week", Name: "ShadowGoVPN-VIP-Week", Currency: "usd", Amount: 299, Active: true},
			{ID: 1322, Slug: "nexrayvpn-svip-year", Name: "NexrayVPN-SVIP-Year", Currency: "usd", Amount: 4999, Active: true},
		},
		"Pager":    pagination{Page: 1, Pages: 2, Size: 10, Total: 18, First: 1, Last: 10, Next: "/admin/?view=products&page=2&size=10"},
		"PageSize": 10, "Return": "/admin/?view=products&page=1&size=10",
	}
	var out bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	for _, value := range []string{
		"ShadowGoVPN-VIP-Month", "ShadowGoVPN-VIP-Week", "NexrayVPN-SVIP-Year",
		"共 18 条", "第 1 / 2 页", "rel=\"next\"", "<svg viewBox=\"0 0 24 24\"",
		"中台同步", "同步失败", "catalog notification HTTP 503", "重试同步", `data-has-subscription="true"`, "单次购买", "订阅链接",
		"商品链接", `data-product-slug="shadowgovpn-vip-month"`, `data-product-currency="usd"`, `data-product-slug="nexrayvpn-svip-year"`, "data-payment-link-dialog", `data-link-stripe`,
	} {
		if !strings.Contains(body, value) {
			t.Fatalf("product list omitted %q", value)
		}
	}
	for _, value := range []string{`data-link-yoomoney`, "data-links-template", "data-product-options", "data-links-environment"} {
		if !strings.Contains(body, value) {
			t.Fatalf("product links dialog omitted %q", value)
		}
	}
	if strings.Contains(body, `data-link-nspk`) || strings.Contains(body, `QR NSPK`) || strings.Contains(body, `data-link-bank-card`) || strings.Contains(body, `data-link-sberpay`) {
		t.Fatal("new product links should only offer Stripe and YooMoney")
	}
	if strings.Contains(body, "FirstDiscount") || strings.Contains(body, "RecurringAmount") {
		t.Fatal("product table referenced order-only fields")
	}
}

func TestPaymentLogRendersStripeAndDeliveryStates(t *testing.T) {
	paidAt := time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC)
	data := map[string]any{
		"View": "payment_logs", "Prefix": "", "AdminUser": "manager@example.com",
		"Pager":    pagination{Page: 1, Pages: 1, Size: 10, Total: 1, First: 1, Last: 1},
		"PageSize": 10, "Return": "/admin/?view=payment_logs&page=1&size=10",
		"PaymentLogs": []paymentLogRow{{
			ID: 10000001, Amount: 209, Currency: "usd", Status: "completed", Source: "web",
			Name: "ShadowGoVPN-VIP-Week", Slug: "shadowgovpn-vip-week", Email: "buyer@example.com",
			StripeRef: "pi_test", StripeLabel: "已确认", StripeTone: "green", Method: "stripe", TestMode: true,
			MiddlewareLabel: "中台推送成功", MiddlewareTone: "green", MiddlewareAttempts: 1,
			MiddlewareResult: "confirmed by middleware",
			WebsiteLabel:     "失败", WebsiteTone: "red", WebsiteAttempts: 3, WebsiteResult: "notification HTTP 500",
			CreatedAt: paidAt, PaidAt: sql.NullTime{Time: paidAt, Valid: true},
		}},
	}
	var out bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	for _, value := range []string{
		"支付日志", "支付通道", "中台 V3", "官网回传", "已确认", "中台推送成功",
		"中台已确认接收", "notification HTTP 500", "沙盒",
		"2026-12-03 09:02:03",
	} {
		if !strings.Contains(body, value) {
			t.Fatalf("payment log omitted %q", value)
		}
	}
	if strings.Contains(body, "来源官网</a>") {
		t.Fatal("source-site page is still in the sidebar")
	}
}

func TestPaymentLogStatusLabelsDoNotOverstateDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, status, delivery string
		legacy, applies        bool
		want                   string
	}{
		{"isolated order", "completed", "sandbox", false, true, "未推送（沙盒隔离）"},
		{"queued order", "completed", "queued", false, true, "待发送"},
		{"not paid", "pending", "", false, true, "待付款"},
		{"failed payment", "failed", "", false, true, "未付款"},
		{"no website callback", "completed", "", false, false, "不适用"},
		{"legacy delivery", "completed", "", true, true, "历史未记录"},
		{"failed delivery", "completed", "failed", false, true, "失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			label, _ := paymentDeliveryState(tc.status, false, tc.legacy, tc.delivery, tc.applies, "中台推送成功")
			if label != tc.want {
				t.Fatalf("got %q, want %q", label, tc.want)
			}
		})
	}
	if label, _ := paymentStripeState("pending", "", false); label != "未创建" {
		t.Fatalf("missing Stripe session showed %q", label)
	}
	if label, _ := paymentStripeState("pending", "cs_test_123", false); label != "待付款" {
		t.Fatalf("open Stripe session showed %q", label)
	}
	for _, status := range []string{"processed", "duplicate"} {
		if label, tone := paymentDeliveryState("completed", false, false, status, true, "中台推送成功"); label != "中台推送成功" || tone != "green" {
			t.Fatalf("middleware delivery %q showed %q (%s)", status, label, tone)
		}
	}
	if label, _ := paymentDeliveryState("completed", false, false, "processed", true, "回传成功"); label != "回传成功" {
		t.Fatalf("confirmed website callback showed %q", label)
	}
	if label, _ := paymentDeliveryState("completed", true, false, "processed", true, "回传成功"); label != "沙盒推送成功" {
		t.Fatalf("sandbox website callback showed %q", label)
	}
}

func TestSubscriptionListShowsCancellationAndMiddlewareState(t *testing.T) {
	data := map[string]any{
		"View": "subscriptions", "Prefix": "", "AdminUser": "manager@example.com",
		"Pager":    pagination{Page: 1, Pages: 1, Size: 10, Total: 1, First: 1, Last: 1},
		"PageSize": 10, "Return": "/admin/?view=subscriptions&page=1&size=10",
		"Subscriptions": []subscriptionRow{{
			ID: 10000003, OrderID: 10000002, Status: "active", Next: "2027-01-03 20:00",
			CancelAtEnd: true, SyncStatus: "failed", SyncAttempts: 8, SyncResult: "notification HTTP 503", TestMode: true,
		}},
	}
	var out bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	for _, value := range []string{"中台状态通知", "当前周期结束后停止续费", "中台通知失败", "notification HTTP 503", "重试通知", "已设期末取消", "沙盒测试", "删除测试记录", "/admin/subscription/delete"} {
		if !strings.Contains(body, value) {
			t.Fatalf("subscription list omitted %q", value)
		}
	}
}

func TestSubscriptionDeleteOnlyAllowsSandboxOrders(t *testing.T) {
	for _, test := range []struct {
		name   string
		target sandboxSubscriptionDeleteTarget
		want   bool
	}{
		{name: "sandbox subscription", target: sandboxSubscriptionDeleteTarget{InitialOrderID: 10001, TestMode: true}, want: true},
		{name: "production subscription", target: sandboxSubscriptionDeleteTarget{InitialOrderID: 10002, TestMode: false}},
		{name: "legacy subscription", target: sandboxSubscriptionDeleteTarget{InitialOrderID: 10003, TestMode: true, Legacy: true}},
		{name: "legacy order", target: sandboxSubscriptionDeleteTarget{InitialOrderID: 10004, TestMode: true, OrderLegacy: true}},
		{name: "missing order", target: sandboxSubscriptionDeleteTarget{TestMode: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.target.isSandboxRecord(); got != test.want {
				t.Fatalf("sandbox delete eligibility = %t, want %t", got, test.want)
			}
		})
	}
}

func TestProductionSubscriptionListHasNoDeleteAction(t *testing.T) {
	data := map[string]any{
		"View": "subscriptions", "Prefix": "", "AdminUser": "manager@example.com",
		"Pager": pagination{Page: 1, Pages: 1, Size: 10, Total: 1}, "PageSize": 10,
		"Return":        "/admin/?view=subscriptions",
		"Subscriptions": []subscriptionRow{{ID: 10000004, OrderID: 10000005, Status: "active"}},
	}
	var out bytes.Buffer
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "/admin/subscription/delete") || strings.Contains(out.String(), "删除测试记录") {
		t.Fatal("production subscription rendered a delete action")
	}
}

func TestAdminReturnRejectsExternalAndKeepsList(t *testing.T) {
	a := &app{}
	for _, target := range []string{"https://bad.example/admin/?view=products", "//bad.example/admin/?view=products", "/other/?view=products"} {
		r := httptest.NewRequest("POST", "/admin/product", nil)
		r.PostForm = url.Values{"return": {target}}
		if got := a.adminReturn(r, "products"); strings.Contains(got, "bad.example") || !strings.HasPrefix(got, "/admin/?") {
			t.Fatalf("unsafe return %q", got)
		}
	}
	r := httptest.NewRequest("POST", "/admin/product", nil)
	r.PostForm = url.Values{"return": {"/admin/?view=products&q=hello%26world&page=3&size=20"}}
	u, err := url.Parse(a.adminReturn(r, "products"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("page") != "3" || u.Query().Get("q") != "hello&world" || u.Query().Get("size") != "20" {
		t.Fatal("lost list state")
	}
}
