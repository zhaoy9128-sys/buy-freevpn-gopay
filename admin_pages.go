package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type pagination struct {
	Page, Size, Total, Pages, First, Last int
	Previous, Next                        string
}

func adminView(raw string) string {
	switch raw {
	case "orders", "products", "subscriptions", "deliveries", "sites", "payments":
		return raw
	default:
		return "overview"
	}
}

func adminPageURL(prefix, view, query string, page, size int) string {
	return prefix + "/admin/?" + url.Values{
		"view": {view}, "q": {query}, "page": {strconv.Itoa(page)}, "size": {strconv.Itoa(size)},
	}.Encode()
}

func (a *app) dashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("view") == "payments" {
		a.paymentSettingsPage(w, r)
		return
	}
	ctx := r.Context()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(query) > 254 {
		http.Error(w, "搜索内容过长。", http.StatusBadRequest)
		return
	}
	view := adminView(r.URL.Query().Get("view"))
	// Old bookmarked search links still open the order list.
	if view == "overview" && query != "" {
		view = "orders"
	}
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	if size != 20 && size != 50 {
		size = 10
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	data := map[string]any{"View": view, "Query": query, "Base": a.base, "PageSize": size}
	if view == "overview" {
		var metrics adminMetrics
		err := a.db.QueryRowContext(ctx, `
			SELECT (SELECT count(*) FROM products WHERE active),
			       (SELECT count(*) FROM orders WHERE status='completed' AND NOT test_mode AND NOT legacy),
			       (SELECT count(*) FROM subscriptions s JOIN orders o ON o.id=s.initial_order_id
			        WHERE s.status IN ('active','trialing') AND NOT o.test_mode AND NOT o.legacy),
			       (SELECT count(*) FROM deliveries d JOIN orders o ON o.id=d.order_id
			        WHERE d.status='failed' AND NOT o.test_mode AND NOT o.legacy)`).
			Scan(&metrics.Products, &metrics.Paid, &metrics.Recurring, &metrics.FollowUp)
		if err != nil {
			http.Error(w, "概览暂时不可用。", 503)
			return
		}
		data["Metrics"] = metrics
		a.page(w, "admin", data)
		return
	}
	// Every list uses the same filter in its count and row queries.
	queries := map[string][2]string{
		"orders": {
			"FROM orders WHERE ($1='' OR id::text=$1 OR position(lower($1) in lower(email))>0 OR position(lower($1) in lower(product_slug))>0 OR device_id=$1)",
			"SELECT " + orderFields,
		},
		"products": {
			"FROM products WHERE ($1='' OR position(lower($1) in lower(name))>0 OR position(lower($1) in lower(slug))>0)",
			"SELECT id,slug,name,image,currency,amount,one_time,active",
		},
		"subscriptions": {
			"FROM subscriptions WHERE ($1='' OR id::text=$1 OR initial_order_id::text=$1 OR status=$1)",
			"SELECT id,coalesce(initial_order_id,0),status,coalesce(to_char(next_payment AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI'),'—'),legacy,cancel_at_period_end",
		},
		"deliveries": {
			"FROM deliveries d JOIN orders o ON o.id=d.order_id WHERE ($1='' OR d.order_id::text=$1 OR d.status=$1 OR d.destination=$1)",
			"SELECT d.order_id,d.destination,d.status,d.attempts,d.last_result,o.legacy",
		},
		"sites": {
			"FROM websites WHERE ($1='' OR position(lower($1) in lower(origin))>0)",
			"SELECT origin,callback,token<>''",
		},
	}
	spec := queries[view]
	var total int
	if err := a.db.QueryRowContext(ctx, "SELECT count(*) "+spec[0], query).Scan(&total); err != nil {
		http.Error(w, "暂时无法读取列表。", 503)
		return
	}
	pages := max(1, (total+size-1)/size)
	page = min(page, pages)
	pager := pagination{Page: page, Size: size, Total: total, Pages: pages}
	if total > 0 {
		pager.First = (page-1)*size + 1
		pager.Last = min(page*size, total)
	}
	if page > 1 {
		pager.Previous = adminPageURL(a.prefix, view, query, page-1, size)
	}
	if page < pages {
		pager.Next = adminPageURL(a.prefix, view, query, page+1, size)
	}
	data["Pager"] = pager
	data["Return"] = adminPageURL(a.prefix, view, query, page, size)
	if view == "products" && r.URL.Query().Has("edit") {
		if err := a.loadProductEditor(ctx, r.URL.Query().Get("edit"), data); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
			} else {
				http.Error(w, "商品暂时不可用。", 503)
			}
			return
		}
	}
	ordering := "id DESC"
	if view == "sites" {
		ordering = "origin"
	}
	if view == "deliveries" {
		ordering = "d.order_id DESC,d.destination"
	}
	rows, err := a.db.QueryContext(ctx, spec[1]+" "+spec[0]+" ORDER BY "+ordering+" LIMIT $2 OFFSET $3", query, size, (page-1)*size)
	if err != nil {
		http.Error(w, "暂时无法读取列表。", 503)
		return
	}
	defer rows.Close()
	var products []product
	var orders []order
	var subs []subscriptionRow
	var deliveries []deliveryRow
	var sites []websiteRow
	for rows.Next() {
		switch view {
		case "products":
			var p product
			err = rows.Scan(&p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active)
			products = append(products, p)
		case "orders":
			var o order
			o, err = scanOrder(rows)
			orders = append(orders, o)
		case "subscriptions":
			var s subscriptionRow
			err = rows.Scan(&s.ID, &s.OrderID, &s.Status, &s.Next, &s.Legacy, &s.CancelAtEnd)
			subs = append(subs, s)
		case "deliveries":
			var d deliveryRow
			err = rows.Scan(&d.ID, &d.Destination, &d.Status, &d.Attempts, &d.Result, &d.Legacy)
			deliveries = append(deliveries, d)
		case "sites":
			var s websiteRow
			err = rows.Scan(&s.Origin, &s.Callback, &s.Configured)
			sites = append(sites, s)
		}
		if err != nil {
			http.Error(w, "暂时无法读取列表。", 503)
			return
		}
	}
	if rows.Err() != nil {
		http.Error(w, "暂时无法读取列表。", 503)
		return
	}
	data["Products"], data["Orders"], data["Subscriptions"], data["Deliveries"], data["Websites"] = products, orders, subs, deliveries, sites
	if view == "sites" && r.URL.Query().Has("edit") {
		var site websiteRow
		err = a.db.QueryRowContext(ctx, "SELECT origin,callback,token<>'' FROM websites WHERE origin=$1", r.URL.Query().Get("edit")).Scan(&site.Origin, &site.Callback, &site.Configured)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "暂时无法读取官网配置。", 503)
			return
		}
		data["EditSite"] = site
	}
	a.page(w, "admin", data)
}

func (a *app) loadProductEditor(ctx context.Context, raw string, data map[string]any) error {
	data["Editor"] = true
	if raw == "new" {
		data["EditProduct"] = product{Currency: "usd", OneTime: true, Active: true}
		return nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return sql.ErrNoRows
	}
	var p product
	if err = a.db.QueryRowContext(ctx, "SELECT id,slug,name,image,currency,amount,one_time,active FROM products WHERE id=$1", id).Scan(&p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active); err != nil {
		return err
	}
	rows, err := a.db.QueryContext(ctx, "SELECT scheme,period,interval_count,amount,active,first_discount_percent FROM plans WHERE product_id=$1 ORDER BY scheme", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var pl plan
		if err = rows.Scan(&pl.Scheme, &pl.Period, &pl.Interval, &pl.Amount, &pl.Active, &pl.FirstDiscount); err != nil {
			return err
		}
		p.Plans = append(p.Plans, pl)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	data["EditProduct"] = p
	return nil
}

func (a *app) adminReturn(r *http.Request, view string) string {
	// Accept only the relative, canonical list URL generated by this backend.
	u, err := url.Parse(r.PostForm.Get("return"))
	if err == nil && !u.IsAbs() && u.Host == "" && u.Path == a.prefix+"/admin/" && adminView(u.Query().Get("view")) == view {
		page, _ := strconv.Atoi(u.Query().Get("page"))
		size, _ := strconv.Atoi(u.Query().Get("size"))
		if size != 20 && size != 50 {
			size = 10
		}
		q := u.Query().Get("q")
		if len(q) <= 254 {
			return adminPageURL(a.prefix, view, q, max(page, 1), size)
		}
	}
	return adminPageURL(a.prefix, view, "", 1, 10)
}
