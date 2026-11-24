package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type subscriptionRow struct {
	ID, OrderID         int64
	Status, Next        string
	Legacy, CancelAtEnd bool
}

type deliveryRow struct {
	ID                          int64
	Destination, Status, Result string
	Attempts                    int
	Legacy                      bool
}

type websiteRow struct {
	Origin, Callback string
	Configured       bool
}

type adminMetrics struct {
	Products, Paid, Recurring, FollowUp int
}

func adminStatusLabel(status string) string {
	switch status {
	case "completed":
		return "已付款"
	case "active":
		return "生效中"
	case "pending":
		return "待确认"
	case "failed":
		return "失败"
	case "cancelled", "canceled":
		return "已取消"
	case "refunded":
		return "已退款"
	case "processing", "sending":
		return "处理中"
	case "queued":
		return "待发送"
	case "processed", "duplicate":
		return "已送达"
	case "on-hold", "past_due":
		return "待处理"
	case "trialing":
		return "试用中"
	case "scheduled_test":
		return "沙盒已排期"
	case "sandbox":
		return "沙盒记录"
	}
	if strings.HasPrefix(status, "legacy:") {
		return "历史 · " + adminStatusLabel(strings.TrimPrefix(status, "legacy:"))
	}
	return status
}

func adminStatusTone(status string) string {
	switch strings.TrimPrefix(status, "legacy:") {
	case "completed", "active", "processed", "duplicate":
		return "green"
	case "pending", "processing", "queued", "sending", "past_due", "on-hold":
		return "amber"
	case "failed":
		return "red"
	case "sandbox", "scheduled_test", "trialing":
		return "violet"
	default:
		return "gray"
	}
}

func adminPeriodLabel(period string) string {
	switch period {
	case "week":
		return "周"
	case "month":
		return "月"
	case "year":
		return "年"
	}
	return period
}

func adminMethodLabel(method string) string {
	switch method {
	case "stripe":
		return "Stripe"
	case "stripe_alipay":
		return "支付宝"
	case "stripe_wechat_pay":
		return "微信支付"
	case "":
		return "—"
	}
	return method
}

func (a *app) dashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	data := map[string]any{}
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
		http.Error(w, "Dashboard unavailable", http.StatusServiceUnavailable)
		return
	}
	data["Metrics"] = metrics
	products, err := a.db.QueryContext(ctx, "SELECT id,slug,name,image,currency,amount,one_time,active FROM products ORDER BY id")
	if err != nil {
		http.Error(w, "Database unavailable", 503)
		return
	}
	var list []product
	for products.Next() {
		var p product
		if err = products.Scan(&p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active); err != nil {
			break
		}
		list = append(list, p)
	}
	if err == nil {
		err = products.Err()
	}
	products.Close()
	if err != nil {
		http.Error(w, "Products unavailable", 503)
		return
	}
	for i := range list {
		rows, err := a.db.QueryContext(ctx, "SELECT scheme,period,interval_count,amount FROM plans WHERE product_id=$1 AND active ORDER BY scheme", list[i].ID)
		if err != nil {
			http.Error(w, "Plans unavailable", 503)
			return
		}
		for rows.Next() {
			var p plan
			if err = rows.Scan(&p.Scheme, &p.Period, &p.Interval, &p.Amount); err != nil {
				break
			}
			list[i].Plans = append(list[i].Plans, p)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			http.Error(w, "Plans unavailable", 503)
			return
		}
	}
	data["Products"] = list
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	data["Query"] = q
	rows, err := a.db.QueryContext(ctx, "SELECT "+orderFields+" FROM orders WHERE $1='' OR id::text=$1 OR position(lower($1) in lower(email))>0 OR position(lower($1) in lower(product_slug))>0 OR device_id=$1 ORDER BY id DESC LIMIT 100", q)
	if err != nil {
		http.Error(w, "Orders unavailable", 503)
		return
	}
	var orders []order
	for rows.Next() {
		o, e := scanOrder(rows)
		if e != nil {
			err = e
			break
		}
		orders = append(orders, o)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		http.Error(w, "Orders unavailable", 503)
		return
	}
	data["Orders"] = orders
	rows, err = a.db.QueryContext(ctx, "SELECT id,coalesce(initial_order_id,0),status,coalesce(to_char(next_payment AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI'),'—'),legacy,cancel_at_period_end FROM subscriptions ORDER BY id DESC LIMIT 100")
	if err != nil {
		http.Error(w, "Subscriptions unavailable", 503)
		return
	}
	var subscriptions []subscriptionRow
	for rows.Next() {
		var s subscriptionRow
		if err = rows.Scan(&s.ID, &s.OrderID, &s.Status, &s.Next, &s.Legacy, &s.CancelAtEnd); err != nil {
			break
		}
		subscriptions = append(subscriptions, s)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		http.Error(w, "Subscriptions unavailable", 503)
		return
	}
	data["Subscriptions"] = subscriptions
	rows, err = a.db.QueryContext(ctx, "SELECT d.order_id,d.destination,d.status,d.attempts,d.last_result,o.legacy FROM deliveries d JOIN orders o ON o.id=d.order_id ORDER BY d.order_id DESC,d.destination LIMIT 100")
	if err != nil {
		http.Error(w, "Deliveries unavailable", 503)
		return
	}
	var deliveries []deliveryRow
	for rows.Next() {
		var d deliveryRow
		if err = rows.Scan(&d.ID, &d.Destination, &d.Status, &d.Attempts, &d.Result, &d.Legacy); err != nil {
			break
		}
		deliveries = append(deliveries, d)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		http.Error(w, "Deliveries unavailable", 503)
		return
	}
	data["Deliveries"] = deliveries
	rows, err = a.db.QueryContext(ctx, "SELECT origin,callback,token<>'' FROM websites ORDER BY origin")
	if err != nil {
		http.Error(w, "Websites unavailable", 503)
		return
	}
	var sites []websiteRow
	for rows.Next() {
		var s websiteRow
		if err = rows.Scan(&s.Origin, &s.Callback, &s.Configured); err != nil {
			break
		}
		sites = append(sites, s)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		http.Error(w, "Websites unavailable", 503)
		return
	}
	data["Websites"] = sites
	data["Base"] = a.base
	a.page(w, "admin", data)
}

func boundedForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form", 400)
		return false
	}
	return true
}

func (a *app) saveProduct(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	v := r.PostForm
	slug, name, image, currency := strings.TrimSpace(v.Get("slug")), strings.TrimSpace(v.Get("name")), v.Get("image"), strings.ToLower(v.Get("currency"))
	amount, err := strconv.ParseInt(v.Get("amount"), 10, 64)
	if !slugRE.MatchString(slug) || name == "" || len(name) > 190 || !currencyRE.MatchString(currency) || err != nil || amount <= 0 || amount > 99999999 || len(image) > 512 || (image != "" && !strings.HasPrefix(image, "https://")) {
		http.Error(w, "Invalid product data", 400)
		return
	}
	a.mutate(w, r, "save product", slug, "INSERT INTO products(slug,name,image,currency,amount,one_time,active) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(slug) DO UPDATE SET name=EXCLUDED.name,image=EXCLUDED.image,currency=EXCLUDED.currency,amount=EXCLUDED.amount,one_time=EXCLUDED.one_time,active=EXCLUDED.active", slug, name, image, currency, amount, v.Get("one_time") == "1", v.Get("active") == "1")
}

func (a *app) savePlan(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	v := r.PostForm
	id, e1 := strconv.ParseInt(v.Get("id"), 10, 64)
	n, e2 := strconv.Atoi(v.Get("interval"))
	amount, e3 := strconv.ParseInt(v.Get("amount"), 10, 64)
	period, scheme := v.Get("period"), v.Get("scheme")
	validInterval := map[string]int{"week": 52, "month": 36, "year": 3}
	if e1 != nil || id < 1 || e2 != nil || n < 1 || n > validInterval[period] || e3 != nil || amount < 1 || amount > 99999999 || !idRE.MatchString(scheme) {
		http.Error(w, "Invalid plan data", 400)
		return
	}
	a.mutate(w, r, "save plan", strconv.FormatInt(id, 10)+"/"+scheme, "INSERT INTO plans(product_id,scheme,period,interval_count,amount,active) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(product_id,scheme) DO UPDATE SET period=EXCLUDED.period,interval_count=EXCLUDED.interval_count,amount=EXCLUDED.amount,active=EXCLUDED.active", id, scheme, period, n, amount, v.Get("active") == "1")
}

func (a *app) saveWebsite(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	v := r.PostForm
	origin, callback, secret := normalOrigin(v.Get("origin")), strings.TrimSpace(v.Get("callback")), strings.TrimSpace(v.Get("token"))
	u, err := url.Parse(callback)
	if origin == "" || len(callback) > 512 || len(secret) > 256 || strings.ContainsAny(secret, "\r\n") || (callback != "" && (err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443"))) {
		http.Error(w, "Invalid website configuration", 400)
		return
	}
	a.mutate(w, r, "save website", origin, "INSERT INTO websites(origin,callback,token) VALUES($1,$2,$3) ON CONFLICT(origin) DO UPDATE SET token=CASE WHEN EXCLUDED.token<>'' THEN EXCLUDED.token WHEN websites.callback=EXCLUDED.callback THEN websites.token ELSE '' END,callback=EXCLUDED.callback", origin, callback, secret)
}

func (a *app) retryDelivery(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	id, e := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	dest := r.PostForm.Get("destination")
	if e != nil || id < 1 || (dest != "middleware" && dest != "website") {
		http.Error(w, "Invalid delivery", 400)
		return
	}
	a.mutate(w, r, "retry delivery", dest+"/"+strconv.FormatInt(id, 10), "UPDATE deliveries SET status='queued',attempts=0,next_at=now() WHERE order_id=$1 AND destination=$2 AND status='failed' AND EXISTS(SELECT 1 FROM orders WHERE id=$1 AND NOT legacy AND status='completed')", id, dest)
}

func (a *app) cancelSubscription(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	var stripeID string
	if err != nil || !a.ready() || a.db.QueryRowContext(r.Context(), "SELECT stripe_id FROM subscriptions WHERE id=$1 AND NOT legacy AND status IN ('active','trialing','past_due')", id).Scan(&stripeID) != nil {
		http.Error(w, "Subscription unavailable for cancellation", 400)
		return
	}
	var s stripeSubscription
	err = a.stripe(r.Context(), "POST", "subscriptions/"+url.PathEscape(stripeID), url.Values{"cancel_at_period_end": {"true"}}, "gopay-cancel-"+strconv.FormatInt(id, 10), &s)
	if err != nil {
		http.Error(w, "Stripe did not update the subscription", 502)
		return
	}
	a.mutate(w, r, "cancel subscription at period end", strconv.FormatInt(id, 10), "UPDATE subscriptions SET cancel_at_period_end=$2,status=$3,next_payment=$4 WHERE id=$1", id, s.CancelAtPeriodEnd, s.Status, periodEnd(s))
}

func (a *app) mutate(w http.ResponseWriter, r *http.Request, action, detail, query string, args ...any) {
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Database unavailable", 503)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, query, args...); err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO audit(action,detail) VALUES($1,$2)", action, detail)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		log.Printf("admin action %s failed: %v", action, err)
		http.Error(w, "Change could not be saved", 400)
		return
	}
	section := map[string]string{
		"save product": "products", "save plan": "products", "save website": "sites",
		"retry delivery": "deliveries", "cancel subscription at period end": "subscriptions",
	}[action]
	http.Redirect(w, r, a.prefix+"/admin/#"+section, http.StatusSeeOther)
}

func importLegacy(db *sql.DB, input io.Reader) error {
	var snapshot struct {
		Products      []product
		Orders        []order
		Subscriptions []subscriptionRow
		Deliveries    []deliveryRow
		Origins       []string
	}
	d := json.NewDecoder(io.LimitReader(input, 32<<20))
	if err := d.Decode(&snapshot); err != nil {
		return err
	}
	if len(snapshot.Products) == 0 {
		return errors.New("empty product snapshot")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range snapshot.Products {
		_, err = tx.Exec("INSERT INTO products(id,slug,name,image,currency,amount,one_time,active) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(id) DO NOTHING", p.ID, p.Slug, p.Name, p.Image, p.Currency, p.Amount, p.OneTime, p.Active)
		if err != nil {
			return err
		}
		for _, pl := range p.Plans {
			_, err = tx.Exec("INSERT INTO plans(product_id,scheme,period,interval_count,amount) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING", p.ID, pl.Scheme, pl.Period, pl.Interval, pl.Amount)
			if err != nil {
				return err
			}
			// Remove the inferred ID from the initial preview once the original
			// WooCommerce ID is present. Checkout still accepts the inferred ID.
			alias := strconv.Itoa(pl.Interval) + "_" + pl.Period
			if alias != pl.Scheme {
				if _, err = tx.Exec("DELETE FROM plans WHERE product_id=$1 AND scheme=$2 AND period=$3 AND interval_count=$4 AND amount=$5", p.ID, alias, pl.Period, pl.Interval, pl.Amount); err != nil {
					return err
				}
			}
		}
	}
	for _, o := range snapshot.Orders {
		_, err = tx.Exec("INSERT INTO orders(id,checkout_key,legacy,product_slug,product_name,amount,currency,source,email,user_id,device_id,origin,external_checkout_id,status,payment_method,subscription_id,renewal,legacy_key_hash) VALUES($1,$2,true,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,nullif($15,0),$16,$17) ON CONFLICT(id) DO UPDATE SET status=EXCLUDED.status,legacy_key_hash=EXCLUDED.legacy_key_hash WHERE orders.legacy", o.ID, token(), o.Slug, o.Name, o.Amount, o.Currency, o.Source, o.Email, o.UserID, o.Device, o.Origin, o.ExternalID, o.Status, o.Method, o.SubscriptionID, o.Renewal, o.LegacyKeyHash)
		if err != nil {
			return err
		}
	}
	for _, s := range snapshot.Subscriptions {
		_, err = tx.Exec("INSERT INTO subscriptions(id,initial_order_id,status,next_payment,legacy) VALUES($1,(SELECT id FROM orders WHERE id=$2),$3,nullif($4,'')::timestamptz,true) ON CONFLICT(id) DO NOTHING", s.ID, s.OrderID, s.Status, s.Next)
		if err != nil {
			return err
		}
	}
	for _, d := range snapshot.Deliveries {
		_, err = tx.Exec("INSERT INTO deliveries(order_id,destination,status,attempts,last_result) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING", d.ID, d.Destination, "legacy:"+d.Status, d.Attempts, d.Result)
		if err != nil {
			return err
		}
	}
	for _, origin := range snapshot.Origins {
		if origin = normalOrigin(origin); origin != "" {
			if _, err = tx.Exec("INSERT INTO websites(origin) VALUES($1) ON CONFLICT DO NOTHING", origin); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec("SELECT setval(pg_get_serial_sequence('products','id'),greatest((SELECT max(id) FROM products),(SELECT last_value FROM products_id_seq)))"); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	log.Printf("imported snapshot: %d products, %d orders, %d subscriptions, %d deliveries", len(snapshot.Products), len(snapshot.Orders), len(snapshot.Subscriptions), len(snapshot.Deliveries))
	return nil
}
