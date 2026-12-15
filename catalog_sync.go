package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

type catalogSyncSnapshot struct {
	Version   int64
	UpdatedAt time.Time
	Product   product
	Aliases   []string
}

type catalogSite struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type catalogPrice struct {
	Enabled     bool  `json:"enabled"`
	AmountMinor int64 `json:"amount_minor"`
}

type catalogProductLinks struct {
	YooMoneyWeb string `json:"one_time_yoomoney_web"`
	YooMoneyApp string `json:"one_time_yoomoney_app"`
	OneTimeWeb  string `json:"one_time_web"`
	OneTimeApp  string `json:"one_time_app"`
}

type catalogPlanLinks struct {
	YooMoneyWeb string `json:"yoomoney_web"`
	YooMoneyApp string `json:"yoomoney_app"`
	Web         string `json:"web"`
	App         string `json:"app"`
}

type catalogPlan struct {
	SchemeID                string           `json:"scheme_id"`
	Period                  string           `json:"period"`
	Interval                int              `json:"interval"`
	AmountMinor             int64            `json:"amount_minor"`
	FirstPaymentAmountMinor int64            `json:"first_payment_amount_minor"`
	FirstDiscountPercent    int              `json:"first_discount_percent"`
	Active                  bool             `json:"active"`
	TestPaymentLinks        catalogPlanLinks `json:"test_payment_links"`
	PaymentLinks            catalogPlanLinks `json:"payment_links"`
}

type catalogProduct struct {
	ProductKey       string              `json:"product_key"`
	Slug             string              `json:"slug"`
	Name             string              `json:"name"`
	ImageURL         string              `json:"image_url"`
	Currency         string              `json:"currency"`
	Active           bool                `json:"active"`
	OneTime          catalogPrice        `json:"one_time"`
	TestPaymentLinks catalogProductLinks `json:"test_payment_links"`
	PaymentLinks     catalogProductLinks `json:"payment_links"`
	Plans            []catalogPlan       `json:"plans"`
	Aliases          []string            `json:"aliases"`
}

type catalogSyncPayload struct {
	Event          string         `json:"event"`
	CatalogVersion int64          `json:"catalog_version"`
	UpdatedAt      time.Time      `json:"updated_at"`
	Site           catalogSite    `json:"site"`
	Product        catalogProduct `json:"product"`
}

func enqueueProductSync(ctx context.Context, tx *sql.Tx, productID int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO product_syncs(product_id) VALUES($1)
		ON CONFLICT(product_id) DO UPDATE SET
			version=product_syncs.version+1,
			status='queued',attempts=0,next_at=now(),last_result='',updated_at=now()`, productID)
	return err
}

func catalogStatusLabel(status string) string {
	switch status {
	case "never":
		return "待首次同步"
	case "queued":
		return "等待同步"
	case "sending":
		return "同步中"
	case "processed":
		return "已同步"
	case "failed":
		return "同步失败"
	default:
		return "未知状态"
	}
}

func catalogStatusTone(status string) string {
	switch status {
	case "processed":
		return "green"
	case "queued", "sending":
		return "amber"
	case "failed":
		return "red"
	default:
		return "gray"
	}
}

func catalogPaymentLinks(base string, p product, pl *plan, method string) (web, app string) {
	if !p.Active || pl == nil && !p.OneTime || pl != nil && !pl.Active {
		return "", ""
	}
	if method == "yoomoney" && (p.Currency != "usd" && p.Currency != "rub" || pl != nil && dukPaySubscriptionInterval(pl.Period, pl.Interval) == "") {
		return "", ""
	}
	price := p.Amount
	mode := "&subscribe=0"
	if pl != nil {
		price = pl.Amount
		mode = "&subscribe=1&scheme_id=" + url.QueryEscape(pl.Scheme)
		if method == "yoomoney" && pl.FirstDiscount > 0 {
			mode += "&fixed_price=1"
		}
	}
	prefix := strings.TrimSuffix(base, "/") + "/checkout/?product=" + url.QueryEscape(p.Slug)
	suffix := mode + "&amount=" + apiMoney(price) + "&currency=" + strings.ToUpper(p.Currency) + "&payment_method=" + method
	return prefix + "&source=web&email={email}&userid={userid}" + suffix, prefix + "&source=app&device_id={device_id}" + suffix
}

func makeCatalogPayload(siteName, siteURL string, snapshot catalogSyncSnapshot) catalogSyncPayload {
	p := snapshot.Product
	sandbox := strings.TrimSuffix(siteURL, "/") + "/go-pay"
	testLinks := catalogProductLinks{}
	testLinks.OneTimeWeb, testLinks.OneTimeApp = catalogPaymentLinks(sandbox, p, nil, "stripe")
	testLinks.YooMoneyWeb, testLinks.YooMoneyApp = catalogPaymentLinks(sandbox, p, nil, "yoomoney")
	links := catalogProductLinks{}
	links.OneTimeWeb, links.OneTimeApp = catalogPaymentLinks(siteURL, p, nil, "stripe")
	links.YooMoneyWeb, links.YooMoneyApp = catalogPaymentLinks(siteURL, p, nil, "yoomoney")
	plans := make([]catalogPlan, 0, len(p.Plans))
	for _, plan := range p.Plans {
		web, app := catalogPaymentLinks(siteURL, p, &plan, "stripe")
		yw, ya := catalogPaymentLinks(siteURL, p, &plan, "yoomoney")
		tw, ta := catalogPaymentLinks(sandbox, p, &plan, "stripe")
		tyw, tya := catalogPaymentLinks(sandbox, p, &plan, "yoomoney")
		plans = append(plans, catalogPlan{
			TestPaymentLinks: catalogPlanLinks{Web: tw, App: ta, YooMoneyWeb: tyw, YooMoneyApp: tya},
			SchemeID:         plan.Scheme, Period: plan.Period, Interval: plan.Interval,
			AmountMinor: plan.Amount, FirstPaymentAmountMinor: firstPaymentAmount(plan.Amount, plan.FirstDiscount),
			FirstDiscountPercent: plan.FirstDiscount, Active: plan.Active,
			PaymentLinks: catalogPlanLinks{Web: web, App: app, YooMoneyWeb: yw, YooMoneyApp: ya},
		})
	}
	aliases := make([]string, len(snapshot.Aliases))
	copy(aliases, snapshot.Aliases)
	sort.Strings(aliases)
	return catalogSyncPayload{
		Event: "woocommerce_product_upsert", CatalogVersion: snapshot.Version, UpdatedAt: snapshot.UpdatedAt,
		Site: catalogSite{Name: siteName, URL: siteURL},
		Product: catalogProduct{
			ProductKey: p.Slug, Slug: p.Slug, Name: p.Name, ImageURL: p.Image,
			Currency: strings.ToUpper(p.Currency), Active: p.Active,
			OneTime:          catalogPrice{Enabled: p.OneTime, AmountMinor: p.Amount},
			TestPaymentLinks: testLinks, PaymentLinks: links, Plans: plans, Aliases: aliases,
		},
	}
}

func (a *app) loadCatalogSnapshot(ctx context.Context, productID int64) (catalogSyncSnapshot, error) {
	tx, err := a.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return catalogSyncSnapshot{}, err
	}
	defer tx.Rollback()
	var snapshot catalogSyncSnapshot
	p := &snapshot.Product
	err = tx.QueryRowContext(ctx, `
		SELECT s.version,s.updated_at,p.id,p.slug,p.name,p.image,p.currency,p.amount,p.one_time,p.active
		FROM product_syncs s JOIN products p ON p.id=s.product_id WHERE p.id=$1`, productID).
		Scan(&snapshot.Version, &snapshot.UpdatedAt, &p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active)
	if err != nil {
		return catalogSyncSnapshot{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT scheme,period,interval_count,amount,active,first_discount_percent,product_code FROM plans WHERE product_id=$1 ORDER BY scheme", productID)
	if err != nil {
		return catalogSyncSnapshot{}, err
	}
	for rows.Next() {
		var plan plan
		if err = rows.Scan(&plan.Scheme, &plan.Period, &plan.Interval, &plan.Amount, &plan.Active, &plan.FirstDiscount, &plan.ProductCode); err != nil {
			rows.Close()
			return catalogSyncSnapshot{}, err
		}
		p.Plans = append(p.Plans, plan)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return catalogSyncSnapshot{}, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT slug FROM product_slug_aliases WHERE product_id=$1 ORDER BY slug", productID)
	if err != nil {
		return catalogSyncSnapshot{}, err
	}
	for rows.Next() {
		var alias string
		if err = rows.Scan(&alias); err != nil {
			rows.Close()
			return catalogSyncSnapshot{}, err
		}
		snapshot.Aliases = append(snapshot.Aliases, alias)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return catalogSyncSnapshot{}, err
	}
	if err = tx.Commit(); err != nil {
		return catalogSyncSnapshot{}, err
	}
	return snapshot, nil
}

func (a *app) sendCatalogSnapshot(ctx context.Context, snapshot catalogSyncSnapshot) (string, error) {
	base := normalOrigin(os.Getenv("GOPAY_V3_ORIGIN"))
	appID, secret := os.Getenv("GOPAY_V3_APP_ID"), os.Getenv("GOPAY_V3_TOKEN")
	if base == "" || appID == "" || secret == "" {
		return "", errors.New("middleware catalog endpoint or credentials are missing")
	}
	siteName := os.Getenv("GOPAY_SITE_NAME")
	if siteName == "" {
		siteName = "Buy VPN"
	}
	payload := makeCatalogPayload(siteName, a.base, snapshot)
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	target := base + "/api/v3/application/woocommerce/product/sync"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-App-Id", appID)
	req.Header.Set("X-App-Token", secret)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("%s/%s/%d", a.base, snapshot.Product.Slug, snapshot.Version))
	resp, err := a.hc.Do(req)
	if err != nil {
		return "", errors.New("catalog notification network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("catalog notification HTTP %d", resp.StatusCode)
	}
	var ack struct {
		Data struct {
			Processed  bool   `json:"processed"`
			Duplicate  bool   `json:"duplicate"`
			ProductKey string `json:"product_key"`
		} `json:"data"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ack); err != nil {
		return "", errors.New("invalid catalog confirmation response")
	}
	if ack.Data.ProductKey != "" && ack.Data.ProductKey != snapshot.Product.Slug {
		return "", errors.New("catalog confirmation product key mismatch")
	}
	if !ack.Data.Processed && !ack.Data.Duplicate {
		return "", errors.New("middleware did not confirm catalog update")
	}
	if ack.Data.Duplicate {
		return "confirmed duplicate product " + snapshot.Product.Slug, nil
	}
	return "confirmed product " + snapshot.Product.Slug, nil
}

func (a *app) runCatalogSyncs() {
	for {
		if !a.syncNextCatalogProduct() {
			time.Sleep(time.Second)
		}
	}
}

func (a *app) syncNextCatalogProduct() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	var productID, leasedVersion int64
	var attempt int
	err := a.db.QueryRowContext(ctx, `
		WITH next AS (
			SELECT product_id FROM product_syncs
			WHERE status IN ('queued','sending','failed') AND next_at<=now()
			ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE product_syncs s SET attempts=s.attempts+1,status='sending',next_at=now()+interval '45 seconds'
		FROM next WHERE s.product_id=next.product_id
		RETURNING s.product_id,s.version,s.attempts`).Scan(&productID, &leasedVersion, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		log.Print("catalog sync storage: ", err)
		return false
	}
	snapshot, err := a.loadCatalogSnapshot(ctx, productID)
	if err == nil && snapshot.Version != leasedVersion {
		return true
	}
	result := ""
	if err == nil {
		result, err = a.sendCatalogSnapshot(ctx, snapshot)
	}
	status := "processed"
	if err != nil {
		status, result = "queued", err.Error()
		if attempt >= 8 {
			status = "failed"
		}
	}
	delay := 5 * (1 << min(attempt, 9))
	saveCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_, saveErr := a.db.ExecContext(saveCtx, `
		UPDATE product_syncs SET status=$4,last_result=$5,
			synced_version=CASE WHEN $4='processed' THEN $2 ELSE synced_version END,
			last_synced_at=CASE WHEN $4='processed' THEN now() ELSE last_synced_at END,
			next_at=now()+make_interval(secs => $6)
		WHERE product_id=$1 AND version=$2 AND attempts=$3`, productID, leasedVersion, attempt, status, result, float64(delay))
	if saveErr != nil {
		log.Print("record catalog sync result: ", saveErr)
	}
	return true
}

func (a *app) retryCatalogSync(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	productID, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	if err != nil || productID < 1 {
		http.Error(w, "Invalid product", http.StatusBadRequest)
		return
	}
	a.mutate(w, r, "retry catalog sync", strconv.FormatInt(productID, 10), `
		UPDATE product_syncs SET status='queued',attempts=0,next_at=now(),last_result='',updated_at=now()
		WHERE product_id=$1 AND status='failed'`, productID)
}
