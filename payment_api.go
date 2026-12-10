package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type paymentAPIClient struct {
	ID, Name, Callback, TestCallback string
	Active                           bool
}
type paymentAPIClientContext struct{}
type paymentAPIProviderContext struct{}

var apiClientRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{2,63}$`)
var apiRequestRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
var apiAmountRE = regexp.MustCompile(`^[0-9]{1,8}(\.[0-9]{1,2})?$`)

func apiError(w http.ResponseWriter, status int, code, message string) {
	respond(w, status, map[string]any{"success": false, "error": map[string]string{"code": code, "message": message}})
}
func parseAPIAmount(raw string) (int64, error) {
	if !apiAmountRE.MatchString(raw) {
		return 0, errors.New("amount must be a positive decimal with at most two fractional digits")
	}
	parts := strings.SplitN(raw, ".", 2)
	whole, _ := strconv.ParseInt(parts[0], 10, 64)
	cents := whole * 100
	if len(parts) == 2 {
		fractional := parts[1]
		if len(fractional) == 1 {
			fractional += "0"
		}
		n, _ := strconv.ParseInt(fractional, 10, 64)
		cents += n
	}
	if cents <= 0 || cents > 99999999 {
		return 0, errors.New("amount must be between 0.01 and 999999.99")
	}
	return cents, nil
}
func apiMoney(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }

func apiPaymentMethod(requested, region string) string {
	if requested == "stripe-subscription" {
		return "stripe"
	}
	if requested == "dukpay-subscription" || strings.HasPrefix(requested, "dukpay/") {
		return "dukpay"
	}
	if requested == "stripe" || requested == "dukpay" {
		return requested
	}
	if region == "RU" {
		return "dukpay"
	}
	return "stripe"
}

func (a *app) paymentAPIAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Client-Id")
		auth := r.Header.Get("Authorization")
		if !apiClientRE.MatchString(id) || !strings.HasPrefix(auth, "Bearer ") || len(auth) > 512 {
			apiError(w, 401, "unauthorized", "Invalid client credentials")
			return
		}
		var c paymentAPIClient
		var expected string
		err := a.db.QueryRowContext(r.Context(), "SELECT id,name,callback,active,token_hash FROM payment_api_clients WHERE id=$1", id).Scan(&c.ID, &c.Name, &c.Callback, &c.Active, &expected)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			apiError(w, 503, "storage_unavailable", "Payment service unavailable")
			return
		}
		actual := hashToken(strings.TrimPrefix(auth, "Bearer "))
		if err != nil || !c.Active || subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
			apiError(w, 401, "unauthorized", "Invalid client credentials")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), paymentAPIClientContext{}, c)))
	}
}

type paymentAPIRequest struct {
	RequestID   string      `json:"request_id"`
	Product     string      `json:"product"`
	ProductCode string      `json:"product_code"`
	Email       string      `json:"email"`
	Amount      json.Number `json:"amount"`
	Currency    string      `json:"currency"`
	Method      string      `json:"payment_method"`
	Region      string      `json:"region"`
	ClientIP    string      `json:"client_ip"`
	Phone       string      `json:"phone"`
	DeviceOS    string      `json:"device_os"`
	Interval    string      `json:"interval"`
	Count       int         `json:"interval_count"`
	DeviceID    string      `json:"device_id"`
}

func (a *app) createPaymentAPI(w http.ResponseWriter, r *http.Request) {
	c := r.Context().Value(paymentAPIClientContext{}).(paymentAPIClient)
	var body paymentAPIRequest
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	d.DisallowUnknownFields()
	if d.Decode(&body) != nil || d.Decode(new(any)) != io.EOF {
		apiError(w, 400, "invalid_json", "Invalid JSON request")
		return
	}
	if body.RequestID == "" {
		body.RequestID = r.Header.Get("Idempotency-Key")
	}
	if header := r.Header.Get("Idempotency-Key"); header != "" && header != body.RequestID {
		apiError(w, 400, "invalid_request_id", "Request IDs must match")
		return
	}
	body.Product = strings.TrimSpace(body.Product)
	body.Email = cleanEmail(body.Email)
	body.Currency = strings.ToLower(body.Currency)
	if body.Currency == "" {
		body.Currency = "usd"
	}
	provider, _ := r.Context().Value(paymentAPIProviderContext{}).(string)
	if provider == "" {
		provider = "auto"
	}
	body.Method = provider
	regionInput, ipInput := strings.TrimSpace(body.Region), strings.TrimSpace(body.ClientIP)
	body.Region = paymentRegion(regionInput)
	body.ClientIP = publicPaymentIP(ipInput)
	amount, err := parseAPIAmount(body.Amount.String())
	if body.Product == "" {
		body.Product = "Website purchase"
	}
	if body.ProductCode == "" {
		body.ProductCode = "external-" + c.ID
	}
	if err != nil || (regionInput != "" && body.Region == "") || (ipInput != "" && body.ClientIP == "") || !apiRequestRE.MatchString(body.RequestID) || len(body.Product) > 255 || body.Email == "" || !apiRequestRE.MatchString(body.ProductCode) || (!currencyRE.MatchString(body.Currency) && body.Currency != "rub") {
		apiError(w, 400, "invalid_payment", "Provide request_id, email, positive amount, currency and a valid region or client_ip")
		return
	}
	interval, count := "", 0
	if strings.HasSuffix(provider, "-subscription") {
		interval, count = body.Interval, body.Count
		if count == 0 {
			count = 1
		}
		if interval == "quarter" && count == 1 {
			interval, count = "month", 3
		}
		if !validAPIInterval(interval, count) {
			apiError(w, 400, "invalid_interval", "Provide a supported subscription interval and positive interval_count")
			return
		}
	} else if body.Interval != "" || body.Count != 0 {
		apiError(w, 400, "invalid_interval", "Use the subscription endpoint for recurring payments")
		return
	}
	if provider == "dukpay-subscription" {
		if body.DeviceOS == "" {
			body.DeviceOS = "Windows"
		}
		if body.Currency != "rub" || body.ClientIP == "" || !apiRequestRE.MatchString(body.DeviceID) || (body.DeviceOS != "" && body.DeviceOS != "Windows" && body.DeviceOS != "Android" && body.DeviceOS != "iOS") || body.Phone != "" {
			apiError(w, 400, "invalid_dukpay_subscription", "DukPay subscriptions require RUB, client_ip and a valid device_id; device_os is optional")
			return
		}
		if amount < 100 || amount > 25000000 || dukPaySubscriptionInterval(interval, count) == "" {
			apiError(w, 400, "invalid_dukpay_subscription", "Provide a supported DukPay subscription interval and amount")
			return
		}
	}
	var direct dukPayChannel
	var directProperties map[string]string
	if channelSlug := r.PathValue("channel"); channelSlug != "" {
		for _, channel := range dukPayChannels {
			if channel.Slug == channelSlug {
				direct = channel
				break
			}
		}
		if direct.Code == "" {
			apiError(w, 404, "unknown_channel", "Unknown DukPay channel")
			return
		}
		if body.ClientIP == "" {
			apiError(w, 400, "buyer_ip_required", "client_ip is required for Russian DukPay payments")
			return
		}
		if body.Currency != "usd" && body.Currency != "rub" {
			apiError(w, 400, "unsupported_currency", "DukPay supports USD and RUB orders only")
			return
		}
		if !direct.allows(order{Currency: body.Currency, Amount: amount}) {
			apiError(w, 400, "amount_outside_channel_limits", "The amount is outside the selected payment method limits")
			return
		}
		phone := ""
		if direct.Code == "DCB" {
			phone = dukPayMobileNumber(body.Phone)
			if phone == "" {
				apiError(w, 400, "invalid_phone", "Provide a Russian mobile number for carrier billing")
				return
			}
		}
		if (body.Phone != "" && direct.Code != "DCB") || (body.DeviceOS != "" && direct.Code != "TINKOFF_PAY") || body.DeviceID != "" {
			apiError(w, 400, "invalid_channel_fields", "phone is for DCB and device_os is for Tinkoff Pay")
			return
		}
		body.Phone = phone
		directProperties = dukPayProperties(direct.Code, body.ClientIP, body.Product, "", phone)
		if direct.Code == "TINKOFF_PAY" {
			if body.DeviceOS == "" {
				body.DeviceOS = "Windows"
			}
			switch body.DeviceOS {
			case "Windows":
			case "iOS", "Android":
				directProperties["device"], directProperties["os"] = "mobile", body.DeviceOS
			default:
				apiError(w, 400, "invalid_device_os", "device_os must be Windows, Android or iOS")
				return
			}
		}
		body.Method = "dukpay/" + direct.Slug
	} else if provider != "dukpay-subscription" && (body.Phone != "" || body.DeviceOS != "" || body.DeviceID != "") {
		apiError(w, 400, "invalid_channel_fields", "Additional buyer details are only supported by the matching DukPay endpoint")
		return
	}
	o, err := a.reservePaymentAPI(r.Context(), c.ID, body, amount, interval, count)
	if errors.Is(err, errAPIPaymentInputChanged) {
		apiError(w, 409, "idempotency_conflict", "This request_id already uses different payment details")
		return
	}
	if errors.Is(err, errAPISubscriptionExists) {
		apiError(w, 409, "subscription_exists", "A subscription for this buyer and product already exists")
		return
	}
	if err != nil {
		apiError(w, 503, "storage_unavailable", "Unable to reserve payment")
		return
	}
	if o.Name != body.Product || o.Slug != body.ProductCode || o.Email != body.Email || o.Amount != amount || o.Currency != body.Currency || o.APIRequestedMethod != body.Method || o.Region != body.Region || o.ClientIP != body.ClientIP || o.Period != interval || o.Interval != count || o.Device != body.DeviceID {
		apiError(w, 409, "idempotency_conflict", "This request_id already uses different payment details")
		return
	}
	if o.Status == "completed" {
		respond(w, 200, a.paymentAPIResponse(o, a.receiptURL(o.Key)))
		return
	}
	if o.Status != "pending" {
		apiError(w, 409, "payment_closed", "This payment is closed; use a new request_id for a new purchase")
		return
	}
	if o.TestMode != a.isSandbox() {
		snapshot, configErr := a.snapshotForOrderMode(r.Context(), o.TestMode)
		if configErr != nil {
			apiError(w, 503, "not_configured", "Payment environment is unavailable")
			return
		}
		a = &snapshot
	}
	method, region, source, buyerIP := o.Method, o.DetectedRegion, o.RegionSource, o.ClientIP
	if method == "" {
		region = lookupPaymentRegion(r.Context(), buyerIP)
		source = "website_ip"
		if region == "" {
			region = o.Region
			source = "website"
		}
		if region == "" {
			source = "unknown"
		}
		method = apiPaymentMethod(o.APIRequestedMethod, region)
	}
	if method == "dukpay" {
		if o.Currency != "usd" && o.Currency != "rub" {
			apiError(w, 400, "unsupported_currency", "DukPay supports USD and RUB orders only")
			return
		}
		if buyerIP == "" {
			apiError(w, 400, "buyer_ip_required", "client_ip is required for Russian DukPay payments")
			return
		}
	} else if !a.ready() {
		apiError(w, 503, "not_configured", "Stripe payments are not configured for this environment")
		return
	}
	var claimed int64
	err = a.db.QueryRowContext(r.Context(), `UPDATE orders SET
		payment_method=CASE WHEN payment_method='' THEN $2 ELSE payment_method END,
		detected_region=CASE WHEN payment_method='' THEN $3 ELSE detected_region END,
		region_source=CASE WHEN payment_method='' THEN $4 ELSE region_source END
		WHERE id=$1 AND status='pending' AND (payment_method IN ('',$2)) RETURNING id`, o.ID, method, region, source).Scan(&claimed)
	if err != nil {
		apiError(w, 409, "payment_initialized", "This payment is already initialized with another provider")
		return
	}
	o, err = scanOrder(a.db.QueryRowContext(r.Context(), "SELECT "+orderFields+" FROM orders WHERE id=$1", claimed))
	if err != nil {
		apiError(w, 503, "storage_unavailable", "Unable to load payment")
		return
	}
	if direct.Code != "" || provider == "dukpay-subscription" {
		cfg, err := a.loadDukPayConfig(r.Context(), o.TestMode, true)
		if err != nil {
			apiError(w, 503, "not_configured", "DukPay payments are not configured for this environment")
			return
		}
		var link string
		if provider == "dukpay-subscription" {
			link, err = a.createDukPaySubscription(r.Context(), o, body.DeviceOS, cfg)
		} else {
			link, err = a.openDukPay(r.Context(), o, direct.Code, directProperties, cfg)
		}
		if err != nil {
			apiError(w, 502, "provider_unavailable", "Unable to initialize the DukPay channel; retry with the same request_id")
			return
		}
		respond(w, 200, a.paymentAPIResponse(o, link))
		return
	}
	if method == "dukpay" {
		if !dukPayCheckoutURL(o.ProviderURL) {
			if _, err := a.loadDukPayConfig(r.Context(), o.TestMode, true); err != nil {
				apiError(w, 503, "not_configured", "DukPay payments are not configured for this environment")
				return
			}
		}
		respond(w, 200, a.paymentAPIResponse(o, a.dukPayPaymentURL(o)))
		return
	}
	session, err := a.checkoutSession(r.Context(), o)
	if err != nil || !validProviderURL(session.URL, method) {
		apiError(w, 502, "provider_unavailable", "Unable to initialize the payment provider; retry with the same request_id")
		return
	}
	respond(w, 200, a.paymentAPIResponse(o, session.URL))
}

func (a *app) dukPayPaymentURL(o order) string {
	if dukPayCheckoutURL(o.ProviderURL) {
		return o.ProviderURL
	}
	return a.base + a.prefix + "/pay/?key=" + url.QueryEscape(o.Key)
}

func hostedPaymentMethod(o order, region string) string {
	if o.Method != "" {
		return o.Method
	}
	return apiPaymentMethod(o.APIRequestedMethod, region)
}

func createPaymentAPIForProvider(provider string) func(*app, http.ResponseWriter, *http.Request) {
	return func(a *app, w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), paymentAPIProviderContext{}, provider))
		a.createPaymentAPI(w, r)
	}
}

func validProviderURL(raw, method string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return false
	}
	switch method {
	case "stripe":
		return u.Host == "checkout.stripe.com"
	case "dukpay":
		return dukPayCheckoutURL(raw)
	default:
		return false
	}
}

func (a *app) hostedAPIPayment(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if !keyRE.MatchString(key) {
		http.NotFound(w, r)
		return
	}
	o, err := scanOrder(a.db.QueryRowContext(r.Context(), "SELECT "+orderFields+" FROM orders WHERE checkout_key=$1 AND api_client_id IS NOT NULL AND NOT legacy", key))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if o.Status == "completed" {
		http.Redirect(w, r, a.receiptURL(o.Key), 303)
		return
	}
	if o.Status != "pending" {
		http.Error(w, "Payment is closed", 409)
		return
	}
	if o.APIRequestedMethod == "dukpay-subscription" || strings.HasPrefix(o.APIRequestedMethod, "dukpay/") {
		http.NotFound(w, r)
		return
	}
	region, _, source := resolvePaymentRegion(r.Context(), r, o)
	if o.Method == "" {
		if _, err = a.db.ExecContext(r.Context(), "UPDATE orders SET detected_region=$2,region_source=$3 WHERE id=$1 AND payment_method='' AND (detected_region IS DISTINCT FROM $2 OR region_source IS DISTINCT FROM $3)", o.ID, region, source); err != nil {
			http.Error(w, "Payment unavailable", 503)
			return
		}
	}
	method := hostedPaymentMethod(o, region)
	ready := method == "stripe" && a.ready()
	data := map[string]any{"Order": o, "Key": key, "Region": region, "Method": method, "ProviderName": "Stripe checkout", "Ready": ready}
	if method == "dukpay" {
		if dukPayCheckoutURL(o.ProviderURL) {
			http.Redirect(w, r, o.ProviderURL, 303)
			return
		}
		var selected, link string
		err = a.db.QueryRowContext(r.Context(), "SELECT channel,payment_url FROM dukpay_payments WHERE order_id=$1", o.ID).Scan(&selected, &link)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Payment unavailable", 503)
			return
		}
		if dukPayCheckoutURL(link) {
			http.Redirect(w, r, link, 303)
			return
		}
		type channelOption struct {
			Code, Slug, Name, Hint, Prefix string
			Available, Selected            bool
		}
		options := make([]channelOption, 0, len(dukPayChannels))
		canPay := false
		for _, channel := range dukPayChannels {
			available := channel.allows(o) && (selected == "" || selected == channel.Code)
			canPay = canPay || available
			options = append(options, channelOption{
				Code: channel.Code, Slug: channel.Slug, Name: channel.Name, Hint: channel.Hint, Prefix: a.prefix, Selected: selected == channel.Code,
				Available: available,
			})
		}
		data["Ready"] = a.dukpayReady(o.TestMode)
		data["Channels"] = options
		data["CanPay"] = canPay
		data["ChannelLocked"] = selected != ""
		data["ProviderName"] = "DukPay checkout"
	}
	w.Header().Set("Cache-Control", "no-store")
	if method == "dukpay" {
		a.page(w, "dukpay_checkout", data)
		return
	}
	a.page(w, "api_checkout", data)
}

func (a *app) startHostedAPIPayment(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.base {
		http.Error(w, "Invalid request origin", 403)
		return
	}
	if !boundedForm(w, r) {
		return
	}
	key := r.PostForm.Get("key")
	o, err := scanOrder(a.db.QueryRowContext(r.Context(), "SELECT "+orderFields+" FROM orders WHERE checkout_key=$1 AND api_client_id IS NOT NULL AND NOT legacy", key))
	if err != nil {
		http.Error(w, "Payment unavailable", 404)
		return
	}
	if o.Status == "completed" {
		respond(w, 200, map[string]string{"url": a.receiptURL(o.Key)})
		return
	}
	if o.Status != "pending" {
		http.Error(w, "Payment is closed", 409)
		return
	}
	if o.APIRequestedMethod == "dukpay-subscription" || strings.HasPrefix(o.APIRequestedMethod, "dukpay/") {
		http.NotFound(w, r)
		return
	}
	region, ip, source := resolvePaymentRegion(r.Context(), r, o)
	method := hostedPaymentMethod(o, region)
	if method == "dukpay" {
		if dukPayCheckoutURL(o.ProviderURL) {
			respond(w, 200, map[string]string{"url": o.ProviderURL})
			return
		}
		channel := r.PostForm.Get("dukpay_channel")
		available := false
		for _, option := range dukPayChannels {
			if option.Code == channel {
				available = option.allows(o)
				break
			}
		}
		if !available {
			http.Error(w, "Select a payment method available for this amount", 400)
			return
		}
		var phone string
		if channel == "DCB" {
			phone = dukPayMobileNumber(r.PostForm.Get("dukpay_phone"))
			if phone == "" {
				http.Error(w, "Enter a Russian mobile number for carrier billing", 400)
				return
			}
		}
		if o.ClientIP != "" {
			ip = o.ClientIP
		}
		if ip == "" {
			http.Error(w, "Buyer IP is required for Russian payments", 400)
			return
		}
		cfg, err := a.loadDukPayConfig(r.Context(), o.TestMode, true)
		if err != nil {
			http.Error(w, "DukPay configuration is incomplete for this environment", 503)
			return
		}
		result, err := a.db.ExecContext(r.Context(), "UPDATE orders SET payment_method='dukpay',detected_region=$2,region_source=$3 WHERE id=$1 AND status='pending' AND payment_method IN ('','dukpay')", o.ID, region, source)
		if err != nil {
			http.Error(w, "Payment unavailable", 503)
			return
		}
		if count, _ := result.RowsAffected(); count != 1 {
			http.Error(w, "Payment already initialized; reopen checkout", 409)
			return
		}
		properties := dukPayProperties(channel, ip, o.Name, r.UserAgent(), phone)
		link, err := a.openDukPay(r.Context(), o, channel, properties, cfg)
		if errors.Is(err, errDukPayChannelLocked) {
			http.Error(w, "A payment method is already set for this order. Reopen this checkout to continue.", 409)
			return
		}
		if err != nil {
			http.Error(w, "DukPay could not open the checkout. Reopen this order to check its status before trying again.", 502)
			return
		}
		respond(w, 200, map[string]string{"url": link})
		return
	}
	if !a.ready() {
		http.Error(w, "Stripe payments are not configured for this environment", 503)
		return
	}
	var claimed int64
	err = a.db.QueryRowContext(r.Context(), "UPDATE orders SET payment_method='stripe',detected_region=$2,region_source=$3 WHERE id=$1 AND status='pending' AND (payment_method IN ('','stripe')) RETURNING id", o.ID, region, source).Scan(&claimed)
	if err != nil {
		http.Error(w, "Payment already initialized; reopen checkout", 409)
		return
	}
	o.Method = "stripe"
	s, err := a.checkoutSession(r.Context(), o)
	if err != nil {
		http.Error(w, "Unable to initialize Stripe checkout", 502)
		return
	}
	respond(w, 200, map[string]string{"url": s.URL})
}

func (a *app) paymentAPIResponse(o order, link string) map[string]any {
	paidAt := ""
	if o.PaidAt.Valid {
		paidAt = o.PaidAt.Time.UTC().Format(time.RFC3339)
	}
	method := o.Method
	if method == "" {
		method = "auto"
	}
	requestID := o.ExternalID
	if o.Renewal && strings.HasPrefix(requestID, "~") {
		requestID, _, _ = strings.Cut(strings.TrimPrefix(requestID, "~"), "|")
	}
	return map[string]any{"success": true, "data": map[string]any{"id": o.ID, "request_id": requestID, "product": o.Name, "product_code": o.Slug, "email": o.Email, "amount": apiMoney(o.Amount), "currency": strings.ToUpper(o.Currency), "payment_method": method, "region": o.DetectedRegion, "status": o.Status, "paid": o.Status == "completed", "test_mode": o.TestMode, "payment_url": link, "receipt_url": a.receiptURL(o.Key), "transaction_id": o.Payment, "paid_at": paidAt, "is_subscription": o.Period != "", "is_renewal": o.Renewal, "subscription_id": o.SubscriptionID, "interval": o.Period, "interval_count": o.Interval}}
}

func (a *app) getPaymentAPI(w http.ResponseWriter, r *http.Request) {
	c := r.Context().Value(paymentAPIClientContext{}).(paymentAPIClient)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(w, 404, "not_found", "Payment not found")
		return
	}
	o, err := scanOrder(a.db.QueryRowContext(r.Context(), "SELECT "+orderFields+" FROM orders WHERE id=$1 AND api_client_id=$2 AND NOT legacy AND ($3 OR test_mode)", id, c.ID, a.prefix == ""))
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "not_found", "Payment not found")
		return
	}
	if err != nil {
		apiError(w, 503, "storage_unavailable", "Unable to load payment")
		return
	}
	link := ""
	if o.Status == "completed" {
		link = a.receiptURL(o.Key)
	} else if o.Status == "pending" {
		link = o.ProviderURL
		if o.APIRequestedMethod == "dukpay-subscription" {
			err := a.db.QueryRowContext(r.Context(), "SELECT payment_url FROM dukpay_subscriptions WHERE order_id=$1", o.ID).Scan(&link)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				apiError(w, 503, "storage_unavailable", "Unable to load checkout link")
				return
			}
		} else if strings.HasPrefix(o.APIRequestedMethod, "dukpay/") {
			err := a.db.QueryRowContext(r.Context(), "SELECT payment_url FROM dukpay_payments WHERE order_id=$1", o.ID).Scan(&link)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				apiError(w, 503, "storage_unavailable", "Unable to load checkout link")
				return
			}
		} else if o.Method == "dukpay" {
			link = a.dukPayPaymentURL(o)
		}
	}
	respond(w, 200, a.paymentAPIResponse(o, link))
}

func (a *app) loadPaymentAPIClients(ctx context.Context) ([]paymentAPIClient, error) {
	rows, err := a.db.QueryContext(ctx, "SELECT id,name,callback,test_callback,active FROM payment_api_clients ORDER BY created_at DESC, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	clients := []paymentAPIClient{}
	for rows.Next() {
		var c paymentAPIClient
		if err = rows.Scan(&c.ID, &c.Name, &c.Callback, &c.TestCallback, &c.Active); err != nil {
			return nil, err
		}
		clients = append(clients, c)
	}
	return clients, rows.Err()
}

func (a *app) paymentAPIClientsPage(w http.ResponseWriter, r *http.Request) {
	clients, err := a.loadPaymentAPIClients(r.Context())
	if err != nil {
		http.Error(w, "无法读取支付接口客户端。", http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	data := map[string]any{"View": "api_clients", "Base": a.base, "APIClients": clients}
	for _, client := range clients {
		if client.ID == query.Get("edit") {
			data["EditClient"] = client
		}
		if client.ID == query.Get("saved") {
			data["SavedClient"] = client
		}
	}
	if query.Get("edit") != "" && data["EditClient"] == nil {
		http.NotFound(w, r)
		return
	}
	a.page(w, "admin", data)
}

func (a *app) savePaymentAPIClient(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	testCallback := strings.TrimSpace(r.PostForm.Get("test_callback"))
	id, name, callback := strings.TrimSpace(r.PostForm.Get("id")), strings.TrimSpace(r.PostForm.Get("name")), strings.TrimSpace(r.PostForm.Get("callback"))
	if (testCallback != "" && (!callbackURLValid(testCallback) || len(testCallback) > 2048)) || !apiClientRE.MatchString(id) || name == "" || len(name) > 80 || (callback != "" && (!callbackURLValid(callback) || len(callback) > 2048)) {
		http.Error(w, "请填写有效的客户端 ID、名称和 HTTPS 回调地址。", 400)
		return
	}
	active := r.PostForm.Get("active") == "1"
	var savedID string
	var err error
	switch r.PostForm.Get("action") {
	case "create":
		secret := token() + token()
		sealed, sealErr := sealSetting(secret, "payment-api:"+id)
		if sealErr != nil {
			http.Error(w, "无法配置接口密钥。", http.StatusServiceUnavailable)
			return
		}
		err = a.db.QueryRowContext(r.Context(), `INSERT INTO payment_api_clients(id,name,callback,active,token_hash,token_encrypted,test_callback) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(id) DO NOTHING RETURNING id`, id, name, callback, active, hashToken(secret), sealed, testCallback).Scan(&savedID)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "这个 X-Client-Id 已存在，请在列表中编辑或使用其他 ID。", http.StatusConflict)
			return
		}
	case "update":
		err = a.db.QueryRowContext(r.Context(), `UPDATE payment_api_clients SET name=$2, callback=$3, active=$4, test_callback=$5 WHERE id=$1 RETURNING id`, id, name, callback, active, testCallback).Scan(&savedID)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
	default:
		http.Error(w, "请选择新建或编辑客户端。", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "保存失败。", 503)
		return
	}
	http.Redirect(w, r, a.prefix+"/admin/?view=api_clients&saved="+url.QueryEscape(savedID), http.StatusSeeOther)
}
func (a *app) paymentAPIClientToken(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	var encrypted []byte
	if a.db.QueryRowContext(r.Context(), "SELECT token_encrypted FROM payment_api_clients WHERE id=$1", id).Scan(&encrypted) != nil {
		http.NotFound(w, r)
		return
	}
	secret, err := openSetting(encrypted, "payment-api:"+id)
	if err != nil {
		http.Error(w, "无法读取密钥。", 503)
		return
	}
	respond(w, 200, map[string]string{"client_id": id, "token": secret, "note": "Only configure this token on your website backend. Do not put it in frontend code or URLs."})
}

func (a *app) runPaymentAPIDeliveries() {
	if a.prefix != "" {
		return
	}
	for {
		if !a.deliverPaymentAPI() {
			time.Sleep(time.Second)
		}
	}
}
func (a *app) deliverPaymentAPI() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var id int64
	var attempt int
	err := a.db.QueryRowContext(ctx, `WITH n AS (SELECT order_id FROM payment_api_deliveries WHERE status IN ('queued','sending') AND next_at<=now() ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED) UPDATE payment_api_deliveries d SET status='sending',attempts=attempts+1,next_at=now()+interval '45 seconds' FROM n WHERE d.order_id=n.order_id RETURNING d.order_id,d.attempts`).Scan(&id, &attempt)
	if err != nil {
		return false
	}
	err = a.sendPaymentAPI(ctx, id)
	status, result := "processed", "website confirmed payment"
	if err != nil {
		status, result = "queued", err.Error()
		if attempt >= 10 {
			status = "failed"
		}
	}
	save, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	delay := 5 * (int64(1) << min(attempt, 9))
	a.db.ExecContext(save, "UPDATE payment_api_deliveries SET status=$3,last_result=$4,next_at=now()+make_interval(secs => $5) WHERE order_id=$1 AND attempts=$2", id, attempt, status, result, float64(delay))
	return true
}
func (a *app) sendPaymentAPI(ctx context.Context, id int64) error {
	o, err := scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND status='completed' AND api_client_id IS NOT NULL", id))
	if err != nil {
		return errors.New("payment record unavailable")
	}
	body := a.paymentAPIResponse(o, "")
	body["event"] = "payment.completed"
	body["event_id"] = a.base + "/api-payment/" + strconv.FormatInt(o.ID, 10)
	return a.sendPaymentAPIEvent(ctx, o, body, a.base+"/api-payment/"+strconv.FormatInt(o.ID, 10))
}

func (a *app) sendPaymentAPIEvent(ctx context.Context, o order, body map[string]any, eventID string) error {
	var callback string
	var encrypted []byte
	err := a.db.QueryRowContext(ctx, "SELECT CASE WHEN $2 THEN test_callback ELSE callback END,token_encrypted FROM payment_api_clients WHERE id=$1", o.APIClient, o.TestMode).Scan(&callback, &encrypted)
	if err != nil || callback == "" {
		return errors.New("website callback not configured")
	}
	secret, err := openSetting(encrypted, "payment-api:"+o.APIClient)
	if err != nil {
		return errors.New("website credentials unavailable")
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", callback, bytes.NewReader(raw))
	if err != nil {
		return errors.New("invalid website callback")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Id", o.APIClient)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Idempotency-Key", eventID)
	resp, err := publicCallbackClient.Do(req)
	if err != nil {
		return errors.New("website notification network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("website notification HTTP %d", resp.StatusCode)
	}
	var ack struct{ Success bool }
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ack) != nil || !ack.Success {
		return errors.New("website did not acknowledge payment")
	}
	return nil
}

func (a *app) sendPaymentAPIRefund(ctx context.Context, p refundNotification, clientID string) error {
	o, err := scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND api_client_id=$2", p.Order.ID, clientID))
	if err != nil {
		return errors.New("API payment unavailable")
	}
	body := a.paymentAPIResponse(o, "")
	eventID := a.base + "/api-refund/" + p.Refund.ID + "/" + strconv.FormatInt(p.Refund.Version, 10)
	body["event"] = "payment.refund.updated"
	body["event_id"] = eventID
	body["refund"] = map[string]any{"id": p.Refund.ID, "status": p.Refund.Status, "amount": apiMoney(p.Refund.Amount), "currency": p.Refund.Currency}
	return a.sendPaymentAPIEvent(ctx, o, body, eventID)
}
