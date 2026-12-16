package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed schema.sql
var schema string

//go:embed ui.html
var ui string

//go:embed ui.css
var css string

//go:embed dukpay-checkout.css
var dukPayCheckoutCSS string

//go:embed dukpay-logos/*.png
var dukPayLogos embed.FS

//go:embed ui.js
var js string

//go:embed shadowgo-checkout.css
var shadowGoCSS string

//go:embed shadowgo-checkout.jpg
var shadowGoArtwork string

//go:embed console.html
var consoleHTML string

//go:embed admin_overview.html
var overviewHTML string

//go:embed console.css
var consoleCSS string

//go:embed payment-settings.css
var paymentSettingsCSS string

//go:embed console.js
var consoleJS string

//go:embed controls.js
var controlsJS string

//go:embed controls.css
var controlsCSS string

type app struct {
	paymentMode                                      string
	db                                               *sql.DB
	adminUser                                        string
	base, prefix, adminHash, stripeKey, stripeSecret string
	hc                                               *http.Client
	tmpl                                             *template.Template
}

type product struct {
	ID                               int64
	Slug, Name, Image, Currency      string
	Amount                           int64
	OneTime, Active, HasSubscription bool
	Plans                            []plan
	SyncStatus, SyncResult           string
	SyncAttempts                     int
	SyncVersion                      int64
	SyncAt                           sql.NullTime
}

type plan struct {
	Active                      bool
	Scheme, Period, ProductCode string
	Interval                    int
	FirstDiscount               int
	Amount                      int64
}

type order struct {
	ProductCode                                                                         string
	CreatedAt                                                                           time.Time
	FirstDiscount                                                                       int
	RecurringAmount                                                                     int64
	LegacyKeyHash                                                                       string
	APIClient                                                                           string
	Region, ClientIP, DetectedRegion, RegionSource, APIRequestedMethod, ProviderURL     string
	ID, ProductID, Amount, SubscriptionID                                               int64
	Key, Slug, Name, Image, Currency, Source, Email, UserID, Device, Origin, ExternalID string
	Scheme, Period, Status, Session, Payment, Invoice, Method                           string
	Interval                                                                            int
	Renewal                                                                             bool
	Legacy, TestMode, AllowTestEntitlements                                             bool
	PaidAt                                                                              sql.NullTime
}

const orderFields = "id,checkout_key,coalesce(product_id,0),product_slug,product_name,image,amount,currency,source,email,user_id,device_id,origin,external_checkout_id,scheme,period,interval_count,status,coalesce(stripe_session,''),coalesce(nullif(stripe_payment,''),gateway_reference,''),coalesce(stripe_invoice,''),payment_method,coalesce(subscription_id,0),renewal,paid_at,legacy,test_mode,recurring_amount,first_discount_percent,created_at,allow_test_entitlements,coalesce(api_client_id,''),buyer_region,buyer_ip,detected_region,region_source,api_requested_method,provider_url,catalog_product_code"

func scanOrder(row interface{ Scan(...any) error }) (o order, err error) {
	err = row.Scan(&o.ID, &o.Key, &o.ProductID, &o.Slug, &o.Name, &o.Image, &o.Amount, &o.Currency, &o.Source, &o.Email, &o.UserID, &o.Device, &o.Origin, &o.ExternalID, &o.Scheme, &o.Period, &o.Interval, &o.Status, &o.Session, &o.Payment, &o.Invoice, &o.Method, &o.SubscriptionID, &o.Renewal, &o.PaidAt, &o.Legacy, &o.TestMode, &o.RecurringAmount, &o.FirstDiscount, &o.CreatedAt, &o.AllowTestEntitlements, &o.APIClient, &o.Region, &o.ClientIP, &o.DetectedRegion, &o.RegionSource, &o.APIRequestedMethod, &o.ProviderURL, &o.ProductCode)
	return
}

func main() {
	db, err := sql.Open("pgx", os.Getenv("GOPAY_DB"))
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(8)
	db.SetConnMaxIdleTime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		log.Fatal("schema: ", err)
	}
	cancel()
	if len(os.Args) == 2 && os.Args[1] == "import" {
		if err := importLegacy(db, os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	a := &app{
		db:           db,
		base:         strings.TrimRight(os.Getenv("GOPAY_BASE"), "/"),
		prefix:       strings.TrimRight(os.Getenv("GOPAY_PREFIX"), "/"),
		adminUser:    strings.TrimSpace(os.Getenv("GOPAY_ADMIN_USER")),
		adminHash:    os.Getenv("GOPAY_ADMIN_PASSWORD_HASH"),
		stripeKey:    os.Getenv("GOPAY_STRIPE_KEY"),
		stripeSecret: os.Getenv("GOPAY_STRIPE_WEBHOOK"),
		hc:           &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		tmpl:         newTemplates(),
	}
	if a.adminUser == "" {
		a.adminUser = "admin"
	}
	if a.adminHash == "" {
		a.adminHash = os.Getenv("GOPAY_ADMIN_SHA256")
	}
	baseURL, err := url.Parse(a.base)
	if err != nil || baseURL.Scheme != "https" || baseURL.Host == "" || baseURL.Path != "" || baseURL.User != nil || baseURL.RawQuery != "" || baseURL.Fragment != "" || len(a.adminUser) > 64 || !validAdminHash(a.adminHash) {
		log.Fatal("invalid public origin or administrator configuration")
	}
	if err := a.seedPaymentSettings(context.Background()); err != nil {
		log.Fatal("payment settings initialization: ", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+a.prefix+"/healthz", a.withStripe("active", (*app).health))
	mux.HandleFunc("GET "+a.prefix+"/media/products/{key}", a.productImage)
	mux.HandleFunc("GET "+a.prefix+"/assets/controls-v1.js", asset("application/javascript; charset=UTF-8", controlsJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/controls-v2.js", asset("application/javascript; charset=UTF-8", controlsJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/controls-v1.css", asset("text/css; charset=UTF-8", controlsCSS))
	for _, slug := range []string{"sberpay", "yoomoney"} {
		path := "dukpay-logos/" + slug + ".png"
		logo, err := dukPayLogos.ReadFile(path)
		if err != nil {
			log.Fatal(err)
		}
		mux.HandleFunc("GET "+a.prefix+"/assets/"+path, asset("image/png", string(logo)))
	}
	mux.HandleFunc("GET "+a.prefix+"/assets/dukpay-checkout-v1.css", asset("text/css; charset=UTF-8", dukPayCheckoutCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v10.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v11.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v9.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v7.css", asset("text/css; charset=UTF-8", css))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v8.css", asset("text/css; charset=UTF-8", css))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v8.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v7.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v5.css", asset("text/css; charset=UTF-8", css))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v6.css", asset("text/css; charset=UTF-8", css))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v5.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/ui-v6.js", asset("application/javascript; charset=UTF-8", js))
	mux.HandleFunc("GET "+a.prefix+"/assets/shadowgo-checkout.css", asset("text/css; charset=UTF-8", shadowGoCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/shadowgo-checkout.jpg", asset("image/jpeg", shadowGoArtwork))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v6.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v7.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v8.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/payment-settings-v1.css", asset("text/css; charset=UTF-8", paymentSettingsCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/payment-settings-v2.css", asset("text/css; charset=UTF-8", paymentSettingsCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v13.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v14.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v15.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v16.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v12.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v11.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v12.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v13.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v10.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v9.css", asset("text/css; charset=UTF-8", consoleCSS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v5.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v9.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v10.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v8.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v7.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/assets/console-v6.js", asset("application/javascript; charset=UTF-8", consoleJS))
	mux.HandleFunc("GET "+a.prefix+"/{$}", a.adminHome)
	mux.HandleFunc("GET "+a.prefix+"/checkout/{$}", a.withStripe("checkout", (*app).checkout))
	mux.HandleFunc("GET "+a.prefix+"/checkout/order-received/{id}/{$}", a.legacyReceipt)
	mux.HandleFunc("POST "+a.prefix+"/api/v1/payments", a.paymentAPIAuth(a.withStripe("api", (*app).createPaymentAPI)))
	mux.HandleFunc("POST "+a.prefix+"/api/v1/payments/stripe", a.paymentAPIAuth(a.withStripe("api", createPaymentAPIForProvider("stripe"))))
	mux.HandleFunc("POST "+a.prefix+"/api/v1/payments/dukpay", a.paymentAPIAuth(a.withStripe("api", createPaymentAPIForProvider("dukpay"))))
	mux.HandleFunc("POST "+a.prefix+"/api/v1/payments/dukpay/{channel}", a.paymentAPIAuth(a.withStripe("api", createPaymentAPIForProvider("dukpay"))))
	mux.HandleFunc("GET "+a.prefix+"/api/v1/payments/{id}", a.paymentAPIAuth(a.getPaymentAPI))
	mux.HandleFunc("POST "+a.prefix+"/api/v1/subscriptions/stripe", a.paymentAPIAuth(a.withStripe("api", createPaymentAPIForProvider("stripe-subscription"))))
	mux.HandleFunc("POST "+a.prefix+"/api/v1/subscriptions/dukpay", a.paymentAPIAuth(a.withStripe("api", createPaymentAPIForProvider("dukpay-subscription"))))
	mux.HandleFunc("POST "+a.prefix+"/api/v1/subscriptions/{id}/cancel", a.paymentAPIAuth(a.cancelPaymentAPISubscription))
	mux.HandleFunc("GET "+a.prefix+"/pay/{$}", a.withStripe("order", (*app).hostedAPIPayment))
	mux.HandleFunc("POST "+a.prefix+"/api/payment-order", a.withStripe("start", (*app).startHostedAPIPayment))
	mux.HandleFunc("POST "+a.prefix+"/dukpay/webhook", a.dukpayWebhook)
	if a.prefix == "" {
		mux.HandleFunc("POST /dukpay/webhook/live", func(w http.ResponseWriter, r *http.Request) { a.dukpayWebhookMode(w, r, false) })
	}
	mux.HandleFunc("GET "+a.prefix+"/dukpay/return", a.withStripe("order", (*app).dukpayReturn))
	mux.HandleFunc("POST "+a.prefix+"/admin/payment-client", a.admin(a.savePaymentAPIClient))
	mux.HandleFunc("POST "+a.prefix+"/admin/dukpay", a.admin(a.saveDukPaySettings))
	mux.HandleFunc("GET "+a.prefix+"/admin/payment-client/token", a.admin(a.paymentAPIClientToken))
	mux.HandleFunc("POST "+a.prefix+"/api/payment", a.withStripe("start", (*app).startPayment))
	mux.HandleFunc("POST "+a.prefix+"/api/v3/application/woocommerce/subscription/cancel", a.withStripe("active", (*app).cancelSubscriptionAPI))
	mux.HandleFunc("GET "+a.prefix+"/orders-success/{$}", a.withStripe("order", (*app).receipt))
	mux.HandleFunc("GET "+a.prefix+"/stripe/return", a.withStripe("order", (*app).stripeReturn))
	mux.HandleFunc("POST "+a.prefix+"/nspk/webhook", a.nspkWebhook)
	mux.HandleFunc("GET "+a.prefix+"/nspk/return", a.nspkReturn)
	mux.HandleFunc("POST "+a.prefix+"/stripe/webhook", a.withStripe("webhook", (*app).webhook))
	mux.HandleFunc("GET "+a.prefix+"/admin/login", a.loginPage)
	mux.HandleFunc("POST "+a.prefix+"/admin/login", a.login)
	mux.HandleFunc("POST "+a.prefix+"/admin/logout", a.admin(a.logout))
	mux.HandleFunc("GET "+a.prefix+"/admin/{$}", a.admin(a.withStripe("active", (*app).dashboard)))
	mux.HandleFunc("POST "+a.prefix+"/admin/payments", a.admin(a.savePaymentSettings))
	mux.HandleFunc("POST "+a.prefix+"/admin/product", a.admin(a.saveProduct))
	mux.HandleFunc("POST "+a.prefix+"/admin/plan", a.admin(a.savePlan))
	mux.HandleFunc("POST "+a.prefix+"/admin/catalog/retry", a.admin(a.retryCatalogSync))
	mux.HandleFunc("POST "+a.prefix+"/admin/site", a.admin(a.saveWebsite))
	mux.HandleFunc("POST "+a.prefix+"/admin/retry", a.admin(a.retryDelivery))
	mux.HandleFunc("GET "+a.prefix+"/admin/refund", a.admin(a.refundPage))
	mux.HandleFunc("POST "+a.prefix+"/admin/refund", a.admin(a.requestRefund))
	mux.HandleFunc("POST "+a.prefix+"/admin/refund/retry", a.admin(a.retryRefundSync))
	mux.HandleFunc("POST "+a.prefix+"/admin/subscription/retry", a.admin(a.retrySubscriptionSync))
	mux.HandleFunc("POST "+a.prefix+"/admin/subscription/delete", a.admin(a.deleteSandboxSubscription))
	mux.HandleFunc("POST "+a.prefix+"/admin/cancel", a.admin(a.withStripe("cancel", (*app).cancelSubscription)))
	if os.Getenv("GOPAY_DELIVERY_WORKER") == "1" {
		go a.runPaymentAPIDeliveries()
		go a.runDukPayChecks()
		go a.runDukPaySubscriptionChecks()
		go a.runNSPKChecks()
		go a.runDeliveries()
		go a.runCatalogSyncs()
		go a.runSubscriptionSyncs()
		go a.runRefundSyncs()
		go a.runRegistrations()
	}
	addr := os.Getenv("GOPAY_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:18085"
	}
	server := &http.Server{Addr: addr, Handler: secureHeaders(mux), ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 23 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Print("Go payment server listening on ", addr)
	log.Fatal(server.ListenAndServe())
}

func newTemplates() *template.Template {
	pages := template.Must(template.New("ui").Funcs(template.FuncMap{
		"adminTime": adminTime,
		"linkOptions": func(p product) string {
			links := makeCatalogPayload("", "", catalogSyncSnapshot{Product: p}).Product
			raw, _ := json.Marshal(links)
			return string(raw)
		},
		"adminMoney":            adminMoney,
		"checkoutBrand":         checkoutBrand,
		"isShadowGo":            isShadowGo,
		"billingCycle":          billingCycle,
		"checkoutDisplay":       checkoutDisplay,
		"money":                 func(n int64) string { return strconv.FormatInt(n/100, 10) + "." + strconv.FormatInt(100+n%100, 10)[1:] },
		"upper":                 strings.ToUpper,
		"statusLabel":           adminStatusLabel,
		"statusTone":            adminStatusTone,
		"catalogLabel":          catalogStatusLabel,
		"catalogTone":           catalogStatusTone,
		"subscriptionSyncLabel": subscriptionSyncLabel,
		"subscriptionSyncTone":  subscriptionSyncTone,
		"periodLabel":           adminPeriodLabel,
		"methodLabel":           adminMethodLabel,
		"refundStatus":          refundStatusLabel,
		"orderSupport":          orderSupport,
	}).Parse(ui))
	return template.Must(template.Must(pages.Parse(consoleHTML)).Parse(overviewHTML))
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self' https:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func asset(contentType, body string) http.HandlerFunc {
	sum := sha256.Sum256([]byte(body))
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public,max-age=3600")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		_, _ = w.Write([]byte(body))
	}
}

func token() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (a *app) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := a.db.PingContext(ctx); err != nil {
		http.Error(w, "database unavailable", 503)
		return
	}
	respond(w, 200, map[string]any{"ok": true, "payments_configured": a.ready()})
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (a *app) page(w http.ResponseWriter, name string, data map[string]any) {
	a.pageStatus(w, http.StatusOK, name, data)
}

func (a *app) pageStatus(w http.ResponseWriter, status int, name string, data map[string]any) {
	data["Prefix"] = a.prefix
	if name != "api_checkout" && name != "dukpay_checkout" {
		data["Ready"] = a.ready()
	}
	data["Sandbox"] = a.isSandbox()
	data["NSPKReady"] = a.nspkReady()
	if name == "checkout" {
		dukPayReady, _ := data["DukPayConfigured"].(bool)
		product, hasProduct := data["Product"].(product)
		rubAmount, _ := data["RUBAmount"].(int64)
		eligibleCurrency := hasProduct && (product.Currency == "usd" || product.Currency == "rub")
		channelAvailable := make(map[string]bool, len(dukPayChannels))
		for _, channel := range dukPayChannels {
			price := order{Currency: product.Currency, Amount: product.Amount}
			if channel.Code == "YOOMONEY" {
				price = order{Currency: "rub", Amount: rubAmount}
			}
			channelAvailable[channel.Slug] = dukPayReady && data["Subscribe"] != true && eligibleCurrency && channel.allows(price)
		}
		data["DukPayReady"] = channelAvailable["yoomoney"]
		data["DukPayYooMoneyReady"] = channelAvailable["yoomoney"]
		data["DukPayBankCardReady"] = channelAvailable["bank-card"]
		data["DukPaySberPayReady"] = channelAvailable["sberpay"]
		data["StripeReady"] = a.ready()
		method, _ := data["PaymentMethod"].(string)
		switch {
		case method == "dukpay/yoomoney":
			data["Ready"] = data["DukPayYooMoneyReady"]
			if data["Ready"] != true {
				data["UnavailableMessage"] = "YooMoney is temporarily unavailable."
				if data["StripeReady"] == true {
					data["PaymentMethod"], data["DukPayChannel"], data["Ready"] = "stripe", "", true
				}
			}
		case method == "dukpay/bank-card":
			data["Ready"] = data["DukPayBankCardReady"]
		case method == "dukpay/sberpay":
			data["Ready"] = data["DukPaySberPayReady"]
		case method == "nspk":
			data["Ready"] = data["NSPKReady"]
		case data["Subscribe"] == true:
			data["Ready"] = data["StripeReady"]
		default:
			data["Ready"] = data["StripeReady"] == true
			if data["Ready"] != true && data["DukPayYooMoneyReady"] == true {
				data["PaymentMethod"], data["DukPayChannel"], data["Ready"] = "dukpay/yoomoney", "YOOMONEY", true
			}
		}
	}
	data["NSPKConfigured"] = nspkKey() != ""
	data["NSPKWebhookURL"] = a.base + "/nspk/webhook"
	if name == "login" || name == "admin" {
		w.Header().Set("Referrer-Policy", "same-origin")
	}
	if name == "admin" {
		data["AdminUser"] = a.adminUser
	}
	w.Header().Set("Content-Type", "text/html; charset=UTF-8")
	w.WriteHeader(status)
	if err := a.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Print("render ", name, ": ", err)
	}
}

func (a *app) getProduct(ctx context.Context, slug string) (product, error) {
	var p product
	rows, err := a.db.QueryContext(ctx, "SELECT p.id,p.slug,p.name,p.image,p.currency,p.amount,p.one_time,p.active,coalesce(s.scheme,''),coalesce(s.period,''),coalesce(s.interval_count,0),coalesce(s.amount,0),coalesce(s.first_discount_percent,0),coalesce(s.product_code,'') FROM products p LEFT JOIN plans s ON s.product_id=p.id AND s.active WHERE (p.slug=$1 OR p.id=(SELECT product_id FROM product_slug_aliases WHERE slug=$1)) AND p.active ORDER BY s.scheme", slug)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var pl plan
		if err := rows.Scan(&p.ID, &p.Slug, &p.Name, &p.Image, &p.Currency, &p.Amount, &p.OneTime, &p.Active, &pl.Scheme, &pl.Period, &pl.Interval, &pl.Amount, &pl.FirstDiscount, &pl.ProductCode); err != nil {
			return p, err
		}
		if pl.Scheme != "" {
			p.Plans = append(p.Plans, pl)
		}
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	if p.ID == 0 {
		return p, sql.ErrNoRows
	}
	return p, nil
}

var slugRE = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,127}$")
var idRE = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$")
var deviceRE = regexp.MustCompile("^[a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?$")
var keyRE = regexp.MustCompile("^[a-f0-9]{48}$")

func normalOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	return "https://" + strings.ToLower(u.Host)
}

func (a *app) checkout(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, err := a.getProduct(r.Context(), q.Get("product"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Unable to load checkout", 503)
		return
	}
	source := q.Get("source")
	appDevice := appDeviceFromBillingEmail(q.Get("email"))
	if source == "" {
		source = "app"
		if q.Has("userid") {
			source = "web"
		} else if q.Has("email") && appDevice == "" {
			source = "web"
		}
	}
	if source != "web" && source != "app" {
		http.Error(w, "Invalid checkout source", 400)
		return
	}
	origin := normalOrigin(q.Get("return_origin"))
	if q.Get("return_origin") != "" && origin == "" {
		http.Error(w, "Invalid website", 400)
		return
	}
	userID, device := q.Get("userid"), q.Get("device_id")
	if device == "" {
		device = q.Get("deviceId")
	}
	if device == "" && source == "app" {
		device = appDevice
	}
	if (userID != "" && !idRE.MatchString(userID)) || (device != "" && !deviceRE.MatchString(strings.ToLower(device))) {
		http.Error(w, "Invalid buyer reference", 400)
		return
	}
	subscribe := q.Get("subscribe")
	switch subscribe {
	case "", "0":
		if !p.OneTime {
			http.Error(w, "One-time payment is unavailable for this product", 400)
			return
		}
	case "1":
		if len(p.Plans) == 0 {
			http.Error(w, "Subscription is unavailable for this product", 400)
			return
		}
	default:
		http.Error(w, "Invalid purchase type", 400)
		return
	}
	if q.Has("amount") || q.Has("currency") {
		a.directCheckout(w, r, p, source, device)
		return
	}
	method := q.Get("payment_method")
	if method == "" {
		method = "stripe"
	} else if method == "yoomoney" {
		method = "dukpay/yoomoney"
	}
	directChannel, isDukPay := checkoutDukPayChannel(method)
	if method != "stripe" && method != "nspk" && !isDukPay {
		http.Error(w, "Invalid payment method", 400)
		return
	}
	if isDukPay && subscribe == "1" {
		http.Error(w, "DukPay direct links support one-time payments only", 400)
		return
	}
	if isDukPay && ((p.Currency != "usd" && p.Currency != "rub") || (directChannel.Code != "YOOMONEY" && !directChannel.allows(order{Currency: p.Currency, Amount: p.Amount}))) {
		http.Error(w, "The product currency or amount is not supported by this DukPay channel", 400)
		return
	}
	if method == "nspk" && (subscribe == "1" || !a.nspkReady()) {
		http.Error(w, "QR NSPK is available for live one-time payments only", 400)
		return
	}
	scheme := q.Get("scheme_id")
	if subscribe == "1" && scheme != "" {
		for _, pl := range p.Plans {
			if pl.Scheme == scheme || pl.ProductCode == scheme || strconv.Itoa(pl.Interval)+"_"+pl.Period == scheme {
				scheme = pl.Scheme
				break
			}
		}
	}
	key := token()
	data := map[string]any{"Product": p, "Source": source, "Email": q.Get("email"), "UserID": userID, "Device": device, "Origin": origin, "CheckoutID": q.Get("checkout_id"), "Subscribe": subscribe == "1", "Scheme": scheme, "Key": key, "PaymentMethod": method, "DukPayChannel": directChannel.Code}
	dukPayConfigured := subscribe != "1" && (p.Currency == "usd" || p.Currency == "rub") && a.dukpayReady(a.isSandbox())
	data["DukPayConfigured"] = dukPayConfigured
	if dukPayConfigured && (method == "stripe" || directChannel.Code == "YOOMONEY") {
		switch p.Currency {
		case "rub":
			data["RUBAmount"] = p.Amount
		case "usd":
			if amount, err := usdToRUB(r.Context(), a.hc, p.Amount); err == nil {
				if quote, err := newCheckoutRUBQuote(key, p, a.isSandbox(), amount, time.Now()); err == nil {
					data["RUBAmount"], data["RUBQuote"] = amount, quote
				}
			} else {
				log.Printf("YooMoney checkout exchange rate: %v", err)
			}
		}
	}
	a.page(w, "checkout", data)
}

func cleanEmail(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) > 254 {
		return ""
	}
	e, err := mail.ParseAddress(raw)
	if err != nil || e.Address != raw {
		return ""
	}
	return raw
}

func appDeviceFromBillingEmail(raw string) string {
	email := cleanEmail(raw)
	device, domain, ok := strings.Cut(email, "@")
	if !ok || !strings.EqualFold(domain, "apple.com") {
		return ""
	}
	device = strings.ToLower(device)
	if !deviceRE.MatchString(device) {
		return ""
	}
	return device
}

func (a *app) ready() bool {
	return (strings.HasPrefix(a.stripeKey, "sk_test_") || strings.HasPrefix(a.stripeKey, "rk_test_") || ((strings.HasPrefix(a.stripeKey, "sk_live_") || strings.HasPrefix(a.stripeKey, "rk_live_")) && os.Getenv("GOPAY_LIVE") == "1")) && strings.HasPrefix(a.stripeSecret, "whsec_")
}

func (a *app) isSandbox() bool {
	if a.paymentMode != "" {
		return a.paymentMode == "test"
	}
	return !strings.Contains(a.stripeKey, "_live_")
}
