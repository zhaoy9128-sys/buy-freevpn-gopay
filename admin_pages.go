package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type pagination struct {
	Page, Size, Total, Pages, First, Last int
	Previous, Next                        string
}

func paymentDeliveryState(orderStatus string, showSandboxDelivery bool, legacy bool, deliveryStatus string, applicable bool, successLabel string) (string, string) {
	if !applicable {
		return "不适用", "gray"
	}
	if legacy {
		return "历史未记录", "gray"
	}
	if orderStatus != "completed" {
		if orderStatus == "failed" {
			return "未付款", "gray"
		}
		return "待付款", "gray"
	}
	if deliveryStatus == "sandbox" {
		if showSandboxDelivery {
			return "沙盒隔离", "violet"
		}
		return "未推送（沙盒隔离）", "gray"
	}
	if deliveryStatus == "" {
		return "未排队", "gray"
	}
	if deliveryStatus == "processed" || deliveryStatus == "duplicate" {
		if showSandboxDelivery {
			return "沙盒推送成功", "violet"
		}
		return successLabel, "green"
	}
	if showSandboxDelivery {
		return "沙盒 · " + adminStatusLabel(deliveryStatus), adminStatusTone(deliveryStatus)
	}
	return adminStatusLabel(deliveryStatus), adminStatusTone(deliveryStatus)
}

func paymentStripeState(status, reference string, legacy bool) (string, string) {
	if legacy {
		return "历史订单", "gray"
	}
	switch status {
	case "completed":
		return "已确认", "green"
	case "pending":
		if reference == "" {
			return "未创建", "gray"
		}
		return "待付款", "amber"
	case "processing":
		return "待确认", "amber"
	case "failed":
		return "失败", "red"
	default:
		return adminStatusLabel(status), adminStatusTone(status)
	}
}

func adminView(raw string) string {
	switch raw {
	case "orders", "refunds", "products", "subscriptions", "deliveries", "payment_logs", "payments":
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
	switch r.URL.Query().Get("view") {
	case "payments":
		a.paymentSettingsPage(w, r)
		return
	case "api_clients":
		a.paymentAPIClientsPage(w, r)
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
		overview, err := a.loadOverview(ctx, overviewFilter(r.URL.Query(), a.prefix != "", time.Now()))
		if err != nil {
			http.Error(w, "概览暂时不可用。", 503)
			return
		}
		data["Overview"] = overview
		a.page(w, "admin", data)
		return
	}
	// Every list uses the same filter in its count and row queries.
	queries := map[string][2]string{
		"orders": {
			"FROM orders WHERE ($1='' OR id::text=$1 OR position(lower($1) in lower(email))>0 OR position(lower($1) in lower(product_slug))>0 OR device_id=$1)",
			"SELECT " + orderFields,
		},
		"refunds": {
			paidOrders + ` AND ($1='' OR id::text=$1 OR lower(email)=lower($1)
				OR lower(device_id)=lower($1) OR (source='app' AND device_id<>'' AND lower(device_id || '@apple.com')=lower($1)))`,
			"SELECT " + orderFields,
		},
		"products": {
			"FROM products p LEFT JOIN product_syncs cs ON cs.product_id=p.id WHERE ($1='' OR position(lower($1) in lower(p.name))>0 OR position(lower($1) in lower(p.slug))>0)",
			"SELECT p.id,p.slug,p.name,p.image,p.currency,p.amount,p.one_time,p.active,EXISTS(SELECT 1 FROM plans ps WHERE ps.product_id=p.id AND ps.active),coalesce(cs.status,'never'),coalesce(cs.attempts,0),coalesce(cs.last_result,''),coalesce(cs.version,0),cs.last_synced_at",
		},
		"subscriptions": {
			"FROM subscriptions s LEFT JOIN subscription_syncs ss ON ss.subscription_id=s.id LEFT JOIN orders initial ON initial.id=s.initial_order_id WHERE ($1='' OR s.id::text=$1 OR s.initial_order_id::text=$1 OR s.status=$1 OR 'subscription:'||s.id::text=$1)",
			"SELECT s.id,coalesce(s.initial_order_id,0),s.status,coalesce(to_char(s.next_payment AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI'),'—'),s.legacy,s.cancel_at_period_end,coalesce(ss.status,'never'),coalesce(ss.attempts,0),coalesce(ss.last_result,''),coalesce(initial.test_mode,false),coalesce(initial.legacy,false)",
		},
		"deliveries": {
			"FROM deliveries d JOIN orders o ON o.id=d.order_id WHERE ($1='' OR d.order_id::text=$1 OR d.status=$1 OR d.destination=$1)",
			"SELECT d.order_id,d.destination,d.status,d.attempts,d.last_result,o.legacy",
		},
		"payment_logs": {
			"FROM orders o LEFT JOIN deliveries m ON m.order_id=o.id AND m.destination='middleware' LEFT JOIN deliveries w ON w.order_id=o.id AND w.destination='website' LEFT JOIN payment_api_deliveries ad ON ad.order_id=o.id WHERE ($1='' OR o.id::text=$1 OR position(lower($1) in lower(o.email))>0 OR position(lower($1) in lower(o.user_id))>0 OR position(lower($1) in lower(o.device_id))>0 OR position(lower($1) in lower(o.product_slug))>0 OR position(lower($1) in lower(o.origin))>0 OR position(lower($1) in lower(coalesce(o.stripe_payment,'')))>0 OR position(lower($1) in lower(coalesce(o.stripe_invoice,'')))>0 OR position(lower($1) in lower(coalesce(o.stripe_session,'')))>0)",
			"SELECT o.id,o.product_slug,o.product_name,o.amount,o.currency,o.status,o.payment_method,o.source,o.email,o.user_id,o.device_id,o.origin,o.created_at,o.paid_at,o.renewal,o.test_mode,o.legacy,coalesce(nullif(o.stripe_payment,''),nullif(o.gateway_reference,''),nullif(o.stripe_invoice,''),nullif(o.stripe_session,''),''),coalesce(m.status,''),coalesce(m.attempts,0),coalesce(m.last_result,''),coalesce(w.status,ad.status,''),coalesce(w.attempts,ad.attempts,0),coalesce(w.last_result,ad.last_result,''),coalesce(o.subscription_id,0),(o.period<>'' OR o.renewal OR coalesce(o.subscription_id,0)>0),o.allow_test_entitlements,coalesce(o.api_client_id,'')",
		},
	}
	spec := queries[view]
	if view == "refunds" && a.prefix != "" {
		spec[0] += " AND test_mode"
	}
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
	if view == "deliveries" {
		ordering = "d.order_id DESC,d.destination"
	}
	if view == "payment_logs" {
		ordering = "o.created_at DESC,o.id DESC"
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
	var paymentLogs []paymentLogRow
	for rows.Next() {
		switch view {
		case "products":
			var p product
			err = rows.Scan(&p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active, &p.HasSubscription, &p.SyncStatus, &p.SyncAttempts, &p.SyncResult, &p.SyncVersion, &p.SyncAt)
			products = append(products, p)
		case "orders", "refunds":
			var o order
			o, err = scanOrder(rows)
			orders = append(orders, o)
		case "subscriptions":
			var s subscriptionRow
			err = rows.Scan(&s.ID, &s.OrderID, &s.Status, &s.Next, &s.Legacy, &s.CancelAtEnd, &s.SyncStatus, &s.SyncAttempts, &s.SyncResult, &s.TestMode, &s.OrderLegacy)
			subs = append(subs, s)
		case "deliveries":
			var d deliveryRow
			err = rows.Scan(&d.ID, &d.Destination, &d.Status, &d.Attempts, &d.Result, &d.Legacy)
			deliveries = append(deliveries, d)
		case "payment_logs":
			var p paymentLogRow
			err = rows.Scan(&p.ID, &p.Slug, &p.Name, &p.Amount, &p.Currency, &p.Status, &p.Method, &p.Source, &p.Email, &p.UserID, &p.Device, &p.Origin, &p.CreatedAt, &p.PaidAt, &p.Renewal, &p.TestMode, &p.Legacy, &p.StripeRef, &p.MiddlewareStatus, &p.MiddlewareAttempts, &p.MiddlewareResult, &p.WebsiteStatus, &p.WebsiteAttempts, &p.WebsiteResult, &p.SubscriptionID, &p.SubscriptionPurchase, &p.AllowTestEntitlements, &p.APIClient)
			p.StripeLabel, p.StripeTone = paymentStripeState(p.Status, p.StripeRef, p.Legacy)
			middlewareApplicable := p.APIClient == "" || p.Method == "dukpay"
			p.MiddlewareLabel, p.MiddlewareTone = paymentDeliveryState(p.Status, false, p.Legacy, p.MiddlewareStatus, middlewareApplicable, "中台推送成功")
			p.WebsiteApplicable = (p.Source == "web" && p.Origin != "") || p.APIClient != ""
			p.WebsiteLabel, p.WebsiteTone = paymentDeliveryState(p.Status, p.TestMode, p.Legacy, p.WebsiteStatus, p.WebsiteApplicable, "回传成功")
			paymentLogs = append(paymentLogs, p)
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
	if len(products) > 0 {
		byID := map[int64]*product{}
		ids := make([]int64, 0, len(products))
		for i := range products {
			id := products[i].ID
			byID[id] = &products[i]
			ids = append(ids, id)
		}
		plans, e := a.db.QueryContext(ctx, "SELECT product_id,scheme,period,interval_count,amount,first_discount_percent FROM plans WHERE active AND product_id=ANY($1) ORDER BY amount,scheme", ids)
		if e != nil {
			http.Error(w, "Unable to load billing cycles", 503)
			return
		}
		defer plans.Close()
		for plans.Next() {
			var id int64
			pl := plan{Active: true}
			if plans.Scan(&id, &pl.Scheme, &pl.Period, &pl.Interval, &pl.Amount, &pl.FirstDiscount) != nil {
				http.Error(w, "Unable to load billing cycle", 503)
				return
			}
			byID[id].Plans = append(byID[id].Plans, pl)
		}
		if plans.Err() != nil {
			http.Error(w, "Unable to load billing cycles", 503)
			return
		}
	}
	data["Products"], data["Orders"], data["Subscriptions"], data["Deliveries"], data["PaymentLogs"] = products, orders, subs, deliveries, paymentLogs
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
	if err = a.db.QueryRowContext(ctx, `SELECT p.id,p.slug,p.name,p.image,p.currency,p.amount,p.one_time,p.active,
		coalesce(cs.status,'never'),coalesce(cs.last_result,''),coalesce(cs.attempts,0),coalesce(cs.version,0),cs.last_synced_at
		FROM products p LEFT JOIN product_syncs cs ON cs.product_id=p.id WHERE p.id=$1`, id).
		Scan(&p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active, &p.SyncStatus, &p.SyncResult, &p.SyncAttempts, &p.SyncVersion, &p.SyncAt); err != nil {
		return err
	}
	rows, err := a.db.QueryContext(ctx, "SELECT scheme,period,interval_count,amount,active,first_discount_percent,product_code FROM plans WHERE product_id=$1 ORDER BY scheme", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var pl plan
		if err = rows.Scan(&pl.Scheme, &pl.Period, &pl.Interval, &pl.Amount, &pl.Active, &pl.FirstDiscount, &pl.ProductCode); err != nil {
			return err
		}
		p.Plans = append(p.Plans, pl)
		if pl.Active {
			p.HasSubscription = true
		}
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
