package main

import (
	"bytes"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAdminViewsRenderOneSection(t *testing.T) {
	tmpl := newTemplates()
	for _, view := range []string{"overview", "orders", "products", "subscriptions", "deliveries", "sites"} {
		t.Run(view, func(t *testing.T) {
			data := map[string]any{
				"View": view, "Prefix": "", "AdminUser": "manager@example.com",
				"Metrics": adminMetrics{}, "Pager": pagination{Page: 1, Pages: 1, Size: 10},
				"PageSize": 10, "Return": "/admin/?view=" + view,
			}
			var out bytes.Buffer
			if err := tmpl.ExecuteTemplate(&out, "admin", data); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(out.String(), "<section "); n != 1 {
				t.Fatalf("rendered %d sections", n)
			}
			if !strings.Contains(out.String(), `id="`+view+`"`) {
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
			Plans: []plan{{Scheme: "month", Period: "month", Interval: 1, Amount: 699, Active: false}}}}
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
	if strings.Contains(body, `name="active" value="1" type="checkbox" checked`) {
		t.Fatal("inactive plan unexpectedly enabled")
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
