package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type overviewFilters struct {
	Mode, Currency string
	Days           int
	Start, End     time.Time
}

func overviewFilter(q url.Values, sandboxRoute bool, now time.Time) overviewFilters {
	f := overviewFilters{Mode: "live", Currency: "usd", Days: 30}
	if q.Get("mode") == "test" || sandboxRoute {
		f.Mode = "test"
	}
	if raw := strings.ToLower(q.Get("currency")); raw == "rub" || currencyRE.MatchString(raw) {
		f.Currency = raw
	}
	if days, _ := strconv.Atoi(q.Get("days")); days == 7 || days == 90 {
		f.Days = days
	}
	today := now.In(time.FixedZone("CST", 8*60*60))
	f.End = time.Date(today.Year(), today.Month(), today.Day()+1, 0, 0, 0, 0, today.Location())
	f.Start = f.End.AddDate(0, 0, -f.Days)
	return f
}

type overviewPoint struct {
	Date                  string
	Gross, Refunds, Count int64
}

type overviewGroup struct {
	Label, Color  string
	Count, Amount int64
}

type overviewProduct struct {
	Name, Slug    string
	Count, Amount int64
}

type overviewOrder struct {
	ID                         int64
	Name, Source, Status, Time string
	Amount                     int64
	Renewal                    bool
}

type overviewData struct {
	Gross, Refunds, Paid, PreviousGross                int64
	Created, CohortPaid, Products, Active, CancelAtEnd int64
	PushSuccess, PushPending, PushFailed, PushMissing  int64
	Daily                                              []overviewPoint
	Mix, Sources, States                               []overviewGroup
	Top                                                []overviewProduct
	Recent                                             []overviewOrder
	Filters                                            overviewFilters
	Currencies                                         []string
	Net, Average                                       int64
	Change, Conversion                                 string
	ChartJSON                                          string
}

// Every amount uses one currency and one Stripe mode. Historical imports have
// no reliable payment timestamps, so they are excluded from operational revenue.
const overviewSQL = `
WITH scoped AS MATERIALIZED (
    SELECT * FROM orders WHERE NOT legacy AND test_mode=$1 AND currency=$2
), paid AS MATERIALIZED (
    SELECT * FROM scoped WHERE status='completed' AND paid_at >= $3 AND paid_at < $4
), created AS (
    SELECT * FROM scoped WHERE created_at >= $3 AND created_at < $4
), refunded AS (
    SELECT r.amount,r.observed_at FROM order_refunds r JOIN scoped o ON o.id=r.order_id
    WHERE r.status='succeeded' AND r.observed_at >= $3 AND r.observed_at < $4
), income_days AS (
    SELECT (paid_at AT TIME ZONE 'Asia/Shanghai')::date AS day,sum(amount) AS gross,count(*) AS count
    FROM paid GROUP BY 1
), refund_days AS (
    SELECT (observed_at AT TIME ZONE 'Asia/Shanghai')::date AS day,sum(amount) AS refunds
    FROM refunded GROUP BY 1
), calendar AS (
    SELECT generate_series(($3::timestamptz AT TIME ZONE 'Asia/Shanghai')::date,
           ($4::timestamptz AT TIME ZONE 'Asia/Shanghai')::date - 1,interval '1 day')::date AS day
), recurring AS (
    SELECT s.* FROM subscriptions s JOIN scoped o ON o.id=s.initial_order_id WHERE NOT s.legacy
), pushes AS (
    SELECT d.status FROM paid p LEFT JOIN deliveries d ON d.order_id=p.id AND d.destination='middleware'
), mix AS (
    SELECT CASE WHEN renewal THEN '订阅续费' WHEN period<>'' THEN '订阅首期' ELSE '单次付款' END AS label,
           count(*) AS count,sum(amount) AS amount
    FROM paid GROUP BY 1
), sources AS (
    SELECT CASE source WHEN 'app' THEN 'App' WHEN 'web' THEN '网站' ELSE '其他来源' END AS label,
           count(*) AS count,sum(amount) AS amount FROM paid GROUP BY 1
), states AS (
    SELECT CASE status WHEN 'completed' THEN '已付款' WHEN 'pending' THEN '待付款'
           WHEN 'processing' THEN '确认中' WHEN 'failed' THEN '未完成' ELSE '其他' END AS label,
           count(*) AS count FROM created GROUP BY 1
), top_products AS (
    SELECT product_name AS name,product_slug AS slug,count(*) AS count,sum(amount) AS amount
    FROM paid GROUP BY 1,2 ORDER BY amount DESC,slug LIMIT 5
), recent AS (
    SELECT id,product_name AS name,source,status,amount,renewal,
           to_char(created_at AT TIME ZONE 'Asia/Shanghai','MM-DD HH24:MI') AS time
    FROM created ORDER BY created_at DESC,id DESC LIMIT 6
)
SELECT json_build_object(
    'Gross',coalesce((SELECT sum(amount) FROM paid),0),
    'Refunds',coalesce((SELECT sum(amount) FROM refunded),0),
    'Paid',(SELECT count(*) FROM paid),
    'PreviousGross',coalesce((SELECT sum(amount) FROM scoped WHERE status='completed' AND paid_at >= $5 AND paid_at < $3),0),
    'Created',(SELECT count(*) FROM created),
    'CohortPaid',(SELECT count(*) FROM created WHERE status='completed'),
    'Products',(SELECT count(*) FROM products WHERE active),
    'Active',(SELECT count(*) FROM recurring WHERE status IN ('active','trialing')),
    'CancelAtEnd',(SELECT count(*) FROM recurring WHERE cancel_at_period_end AND status IN ('active','trialing','past_due')),
    'PushSuccess',(SELECT count(*) FROM pushes WHERE status IN ('processed','duplicate')),
    'PushPending',(SELECT count(*) FROM pushes WHERE status IN ('queued','sending')),
    'PushFailed',(SELECT count(*) FROM pushes WHERE status='failed'),
    'PushMissing',(SELECT count(*) FROM pushes WHERE status IS NULL OR status NOT IN ('processed','duplicate','queued','sending','failed')),
    'Daily',(SELECT json_agg(json_build_object('Date',to_char(c.day,'MM-DD'),'Gross',coalesce(i.gross,0),
             'Refunds',coalesce(r.refunds,0),'Count',coalesce(i.count,0)) ORDER BY c.day)
             FROM calendar c LEFT JOIN income_days i USING(day) LEFT JOIN refund_days r USING(day)),
    'Mix',coalesce((SELECT json_agg(json_build_object('Label',label,'Count',count,'Amount',amount) ORDER BY label) FROM mix),'[]'::json),
    'Sources',coalesce((SELECT json_agg(json_build_object('Label',label,'Count',count,'Amount',amount) ORDER BY label) FROM sources),'[]'::json),
    'States',coalesce((SELECT json_agg(json_build_object('Label',label,'Count',count) ORDER BY label) FROM states),'[]'::json),
    'Top',coalesce((SELECT json_agg(t ORDER BY amount DESC,slug) FROM top_products t),'[]'::json),
    'Recent',coalesce((SELECT json_agg(t ORDER BY id DESC) FROM recent t),'[]'::json)
)`

func (a *app) loadOverview(ctx context.Context, f overviewFilters) (overviewData, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var d overviewData
	var body []byte
	err := a.db.QueryRowContext(ctx, overviewSQL, f.Mode == "test", f.Currency, f.Start, f.End, f.Start.AddDate(0, 0, -f.Days)).Scan(&body)
	if err != nil {
		return d, err
	}
	if err = json.Unmarshal(body, &d); err != nil {
		return d, err
	}
	d.Filters = f
	d.Net = d.Gross - d.Refunds
	if d.Paid > 0 {
		d.Average = d.Gross / d.Paid
	}
	d.Change = "上期无收款"
	if d.PreviousGross > 0 {
		d.Change = fmt.Sprintf("较上期 %+.1f%%", 100*float64(d.Gross-d.PreviousGross)/float64(d.PreviousGross))
	}
	d.Conversion = "—"
	if d.Created > 0 {
		d.Conversion = fmt.Sprintf("%.1f%%", 100*float64(d.CohortPaid)/float64(d.Created))
	}
	rows, err := a.db.QueryContext(ctx, "SELECT DISTINCT currency FROM orders WHERE NOT legacy UNION SELECT DISTINCT currency FROM products UNION SELECT $1::text ORDER BY currency", f.Currency)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var currency string
		if err = rows.Scan(&currency); err != nil {
			return d, err
		}
		if currency == "rub" || currencyRE.MatchString(currency) {
			d.Currencies = append(d.Currencies, currency)
		}
	}
	if err = rows.Err(); err != nil {
		return d, err
	}
	colors := []string{"#0f8b72", "#5475e5", "#eaa353"}
	for i := range d.Mix {
		d.Mix[i].Color = colors[i%len(colors)]
	}
	chart, err := json.Marshal(struct {
		Daily    []overviewPoint
		Mix      []overviewGroup
		Currency string
	}{d.Daily, d.Mix, strings.ToUpper(f.Currency)})
	d.ChartJSON = string(chart)
	return d, err
}

func adminMoney(n int64) string {
	if n < 0 {
		return "−" + adminMoney(-n)
	}
	digits := strconv.FormatInt(n/100, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return fmt.Sprintf("%s.%02d", digits, n%100)
}
