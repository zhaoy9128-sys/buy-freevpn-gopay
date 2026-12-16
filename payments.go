package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type stripeSession struct {
	ID            string
	URL           string
	Status        string
	Mode          string
	PaymentStatus string `json:"payment_status"`
	PaymentIntent string `json:"payment_intent"`
	Subscription  string
	Currency      string
	AmountTotal   int64 `json:"amount_total"`
	Metadata      map[string]string
	LiveMode      bool
}

type stripeInvoice struct {
	ID                  string
	Subscription        string
	Customer            string
	Currency            string
	Status              string
	BillingReason       string `json:"billing_reason"`
	AmountPaid          int64  `json:"amount_paid"`
	PaymentIntent       string `json:"payment_intent"`
	SubscriptionDetails struct {
		Metadata map[string]string
	} `json:"subscription_details"`
}

type stripeSubscription struct {
	ID                string
	Status            string
	Customer          string
	CurrentPeriodEnd  int64 `json:"current_period_end"`
	CancelAtPeriodEnd bool  `json:"cancel_at_period_end"`
}

func (a *app) stripe(ctx context.Context, method, path string, form url.Values, idem string, dest any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://api.stripe.com/v1/"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(a.stripeKey, "")
	req.Header.Set("Stripe-Version", "2024-06-20")
	if method == "POST" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := a.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("stripe HTTP %d (request %s)", resp.StatusCode, resp.Header.Get("Request-Id"))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dest)
}

func (a *app) websiteExists(ctx context.Context, origin string) bool {
	if origin == "" {
		return true
	}
	var exists bool
	return a.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM websites WHERE origin=$1)", origin).Scan(&exists) == nil && exists
}

// An unconfigured website return target must not prevent a customer from
// paying. Keep only origins explicitly registered in the website allowlist;
// an empty result disables website callbacks and browser return messaging.
func paymentReturnOrigin(ctx context.Context, raw string, configured func(context.Context, string) bool) string {
	origin := normalOrigin(raw)
	if origin == "" || configured == nil || !configured(ctx, origin) {
		return ""
	}
	return origin
}

func (a *app) startPayment(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.base {
		http.Error(w, "Invalid request origin", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid purchase", 400)
		return
	}
	v := r.PostForm
	p, err := a.getProduct(r.Context(), v.Get("product"))
	if err != nil {
		http.Error(w, "Product unavailable", 404)
		return
	}
	a.launchCheckout(w, r, p, v, false)
}

func (a *app) launchCheckout(w http.ResponseWriter, r *http.Request, p product, v url.Values, direct bool) {
	send := func(link string) {
		if direct {
			http.Redirect(w, r, link, http.StatusSeeOther)
			return
		}
		respond(w, 200, map[string]string{"url": link})
	}
	var err error
	key, source := v.Get("key"), v.Get("source")
	if !keyRE.MatchString(key) || (source != "web" && source != "app") {
		http.Error(w, "Invalid checkout", 400)
		return
	}
	o := order{Key: key, ProductID: p.ID, Slug: p.Slug, Name: p.Name, Image: p.Image, Currency: p.Currency, Amount: p.Amount, Source: source, Email: cleanEmail(v.Get("email"))}
	if source == "app" {
		o.Device = strings.ToLower(v.Get("device_id"))
		if o.Device == "" {
			sum := sha256.Sum256([]byte(key))
			id := hex.EncodeToString(sum[:16])
			o.Device = id[:8] + "-" + id[8:12] + "-4" + id[13:16] + "-8" + id[17:20] + "-" + id[20:32]
		}
		if !deviceRE.MatchString(o.Device) {
			http.Error(w, "Invalid device ID", 400)
			return
		}
	} else {
		o.UserID, o.ExternalID = v.Get("userid"), v.Get("checkout_id")
		if (o.UserID != "" && (!idRE.MatchString(o.UserID) || o.UserID == "0")) || (o.ExternalID != "" && !idRE.MatchString(o.ExternalID)) {
			http.Error(w, "Invalid website buyer reference", 400)
			return
		}
		o.Origin = paymentReturnOrigin(r.Context(), v.Get("return_origin"), a.websiteExists)
		if o.Email == "" {
			http.Error(w, "Enter a valid email address", 400)
			return
		}
	}
	switch v.Get("subscribe") {
	case "1":
		for _, pl := range p.Plans {
			if pl.Scheme == v.Get("scheme_id") || (v.Get("scheme_id") == "" && len(p.Plans) == 1) {
				o.Scheme, o.Period, o.Interval, o.RecurringAmount, o.FirstDiscount = pl.Scheme, pl.Period, pl.Interval, pl.Amount, pl.FirstDiscount
				o.ProductCode = pl.ProductCode
				o.Amount = firstPaymentAmount(pl.Amount, pl.FirstDiscount)
			}
		}
		if o.Period == "" {
			http.Error(w, "Select a subscription plan", 400)
			return
		}
	case "", "0":
		if !p.OneTime {
			http.Error(w, "One-time payment is unavailable for this product", 400)
			return
		}
	default:
		http.Error(w, "Invalid purchase mode", 400)
		return
	}
	method := v.Get("payment_method")
	if method == "" {
		method = "stripe"
	}
	directChannel, isDukPay := checkoutDukPayChannel(method)
	if method != "stripe" && method != "nspk" && !isDukPay {
		http.Error(w, "Invalid payment method", 400)
		return
	}
	if isDukPay {
		o.Method = "dukpay"
	} else {
		o.Method = method
	}
	if direct {
		expected := o.Amount
		if o.Period != "" {
			expected = o.RecurringAmount
		}
		if !validLinkPrice(v, expected, p.Currency) {
			http.Error(w, "The price has changed. Please reopen the product.", 400)
			return
		}
	}
	var cfg dukPayConfig
	if isDukPay {
		if o.Period != "" && (!direct || directChannel.Code != "YOOMONEY" || dukPaySubscriptionInterval(o.Period, o.Interval) == "") {
			http.Error(w, "Unsupported subscription interval or payment method", 400)
			return
		}
		o.ClientIP = paymentClientIP(r)
		if o.ClientIP == "" {
			http.Error(w, "Could not determine the buyer's public IP for YooMoney", 400)
			return
		}
		cfg, err = a.loadDukPayConfig(r.Context(), a.isSandbox(), true)
		if err != nil {
			http.Error(w, "YooMoney is not available for this environment", 503)
			return
		}
	}
	if !isDukPay && !a.ready() {
		http.Error(w, "Payments are being configured", 503)
		return
	}
	if direct && isDukPay {
		if o.Period != "" {
			// The fixed mandate uses the advertised regular price for every debit.
			o.Amount, o.FirstDiscount, o.APIRequestedMethod = o.RecurringAmount, 0, "dukpay-subscription"
		}
		if o.Currency == "usd" {
			o.Amount, err = usdToRUB(r.Context(), a.hc, o.Amount)
			if err != nil {
				http.Error(w, "YooMoney exchange rate unavailable", 503)
				return
			}
			o.Currency = "rub"
		}
		if o.Period != "" {
			o.RecurringAmount = o.Amount
		}
	} else if directChannel.Code == "YOOMONEY" && o.Currency == "usd" {
		amount, err := checkoutRUBAmount(v.Get("rub_quote"), key, p, a.isSandbox(), time.Now())
		if err != nil {
			http.Error(w, "Refresh checkout to get the current YooMoney price.", http.StatusConflict)
			return
		}
		o.Currency, o.Amount = "rub", amount
	}
	if isDukPay && ((o.Currency != "rub" && o.Currency != "usd") || !directChannel.allows(o)) {
		http.Error(w, "This amount or currency is unavailable for the selected payment method.", 400)
		return
	}
	if method == "nspk" && (!a.nspkReady() || o.Period != "" || (o.Currency != "usd" && o.Currency != "rub")) {
		http.Error(w, "QR NSPK is available for one-time USD/RUB payments in live mode only.", 400)
		return
	}
	ctx := r.Context()
	err = a.reserveOrder(ctx, o, a.isSandbox())
	if errors.Is(err, errDuplicateSubscription) {
		var duplicate *pendingSubscriptionError
		if errors.As(err, &duplicate) && duplicate.Key != "" {
			key = duplicate.Key
			o.Key = key
			err = nil
		} else {
			http.Error(w, "An active subscription already exists for this product.", http.StatusConflict)
			return
		}
	}
	if err != nil {
		http.Error(w, "Unable to create order", 503)
		return
	}
	saved, err := scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE checkout_key=$1 AND test_mode=$2 AND NOT legacy", key, a.isSandbox()))
	if err != nil {
		http.Error(w, "Order unavailable", 503)
		return
	}
	if saved.ProductID != o.ProductID || saved.Scheme != o.Scheme || saved.Source != o.Source || !strings.EqualFold(saved.Email, o.Email) || saved.Device != o.Device || saved.UserID != o.UserID || saved.Origin != o.Origin || saved.ExternalID != o.ExternalID {
		http.Error(w, "Open a new checkout when changing your purchase", 409)
		return
	}
	if saved.Status == "completed" {
		send(a.receiptURL(key))
		return
	}
	if direct && saved.Status == "failed" {
		// A closed checkout cannot be charged again. Start a new pending order
		// when the buyer explicitly reopens the product link.
		v.Set("key", token())
		a.launchCheckout(w, r, p, v, true)
		return
	}
	orderMethod := method
	if isDukPay {
		orderMethod = "dukpay"
	}
	reusingPendingOrder := saved.Status == "pending" && saved.Method == orderMethod && orderMethod != ""
	if reusingPendingOrder {
		// An initialized checkout has a locked exchange rate and provider session.
		// Reuse its persisted price on retries even if today's quote changed.
		o.Currency = saved.Currency
		o.Amount = saved.Amount
		o.RecurringAmount = saved.RecurringAmount
		o.FirstDiscount = saved.FirstDiscount
		o.ProductCode = saved.ProductCode
		o.APIRequestedMethod = saved.APIRequestedMethod
	}
	if (!reusingPendingOrder && (saved.Currency != o.Currency || saved.Amount != o.Amount || saved.RecurringAmount != o.RecurringAmount)) || saved.Period != o.Period || saved.Interval != o.Interval || saved.ProductCode != o.ProductCode || saved.APIClient != "" {
		http.Error(w, "Reload checkout to change the payment method or price.", http.StatusConflict)
		return
	}
	// Atomically choose a gateway so retries cannot charge the same order twice
	// through two different providers.
	var claimed int64
	err = a.db.QueryRowContext(ctx, `UPDATE orders SET payment_method=$2
		WHERE id=$1 AND status='pending' AND (payment_method=$2 OR (payment_method='' AND ($2='stripe' OR stripe_session IS NULL OR stripe_session=''))) RETURNING id`, saved.ID, orderMethod).Scan(&claimed)
	if err != nil || (saved.Session != "" && method != "stripe") {
		http.Error(w, "This checkout already uses another payment method. Open a new checkout to change it.", 409)
		return
	}
	if method == "nspk" {
		link, e := a.openNSPK(ctx, saved, r)
		if e != nil {
			log.Printf("order %d QR NSPK: %v", saved.ID, e)
			http.Error(w, "Unable to open QR NSPK payment. Please retry this checkout or contact support.", 502)
			return
		}
		send(link)
		return
	}
	if isDukPay {
		var link string
		var e error
		if saved.Period != "" {
			saved.Method = orderMethod
			link, e = a.createDukPaySubscription(ctx, saved, "", cfg)
		} else {
			link, e = a.openDukPay(ctx, saved, directChannel.Code, dukPayProperties(directChannel.Code, o.ClientIP, saved.Name, "", ""), cfg)
		}
		if e != nil {
			log.Printf("order %d DukPay %s: %v", saved.ID, directChannel.Code, e)
			http.Error(w, "Unable to open YooMoney payment. Reload checkout and try again.", 502)
			return
		}
		send(link)
		return
	}
	s, err := a.checkoutSession(ctx, saved)
	if err != nil {
		log.Printf("order %d checkout: %v", saved.ID, err)
		http.Error(w, "Unable to open the payment provider. Please retry.", 502)
		return
	}
	send(s.URL)
}

func (a *app) receiptURL(key string) string {
	return a.base + a.prefix + "/orders-success/?key=" + url.QueryEscape(key)
}

func (a *app) checkoutSession(ctx context.Context, o order) (stripeSession, error) {
	var session stripeSession
	var expiredSession string
	idempotencyKey := "gopay-checkout-" + o.Key
	if o.Session != "" {
		err := a.stripe(ctx, "GET", "checkout/sessions/"+url.PathEscape(o.Session), nil, "", &session)
		if err == nil {
			if session.Status == "expired" && session.PaymentStatus != "paid" && o.Status == "pending" {
				// Keep the expired ID until its replacement has been persisted, so
				// retries use the same provider idempotency key after a failure.
				expiredSession = o.Session
				idempotencyKey += "-expired-" + o.Session
				o.Session = ""
			} else {
				if !validProviderURL(session.URL, "stripe") {
					return session, errors.New("checkout session has closed or returned an invalid URL")
				}
				_, err = a.db.ExecContext(ctx, "UPDATE orders SET provider_url=$2 WHERE id=$1 AND stripe_session=$3", o.ID, session.URL, o.Session)
				return session, err
			}
		}
		if err != nil {
			return session, err
		}
	}
	session = stripeSession{}
	id := strconv.FormatInt(o.ID, 10)
	cancelQuery := url.Values{"product": {o.Slug}, "source": {o.Source}, "userid": {o.UserID}, "device_id": {o.Device}, "return_origin": {o.Origin}, "checkout_id": {o.ExternalID}}
	if o.Period != "" {
		cancelQuery.Set("subscribe", "1")
		cancelQuery.Set("scheme_id", o.Scheme)
	}
	cancelURL := a.base + a.prefix + "/checkout/?" + cancelQuery.Encode()
	if o.APIClient != "" {
		cancelURL = a.base + a.prefix + "/pay/?key=" + url.QueryEscape(o.Key)
	}
	v := url.Values{
		"mode":                                   {"payment"},
		"success_url":                            {a.base + a.prefix + "/stripe/return?key=" + o.Key + "&session_id={CHECKOUT_SESSION_ID}"},
		"cancel_url":                             {cancelURL},
		"client_reference_id":                    {id},
		"metadata[gopay_order]":                  {id},
		"line_items[0][quantity]":                {"1"},
		"line_items[0][price_data][currency]":    {o.Currency},
		"line_items[0][price_data][unit_amount]": {strconv.FormatInt(o.Amount, 10)},
		"line_items[0][price_data][product_data][name]": {o.Name},
	}
	if o.Email != "" {
		v.Set("customer_email", o.Email)
	}
	if o.Period != "" {
		v.Set("mode", "subscription")
		v.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(renewalAmount(o), 10))
		if o.FirstDiscount > 0 {
			coupon, err := a.firstPaymentCoupon(ctx, o.FirstDiscount)
			if err != nil {
				return session, err
			}
			v.Set("discounts[0][coupon]", coupon)
		}
		v.Set("line_items[0][price_data][recurring][interval]", o.Period)
		v.Set("line_items[0][price_data][recurring][interval_count]", strconv.Itoa(o.Interval))
		v.Set("subscription_data[metadata][gopay_order]", id)
	}
	if err := a.stripe(ctx, "POST", "checkout/sessions", v, idempotencyKey, &session); err != nil {
		return session, err
	}
	if !validProviderURL(session.URL, "stripe") || session.ID == "" {
		return session, errors.New("unexpected checkout session")
	}
	result, err := a.db.ExecContext(ctx, `UPDATE orders SET stripe_session=$2,provider_url=$3 WHERE id=$1
		AND (stripe_session IS NULL OR stripe_session='' OR stripe_session=$2 OR (stripe_session=$4 AND status='pending'))`, o.ID, session.ID, session.URL, expiredSession)
	if err != nil {
		return session, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return session, errors.New("checkout session changed while opening payment")
	}
	return session, nil
}

func (a *app) receipt(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if r.URL.Query().Has("goxvpn_order") {
		a.showLegacyReceipt(w, r, r.URL.Query().Get("goxvpn_order"))
		return
	}
	if !keyRE.MatchString(key) {
		http.NotFound(w, r)
		return
	}
	o, err := scanOrder(a.db.QueryRowContext(r.Context(), "SELECT "+orderFields+" FROM orders WHERE checkout_key=$1 AND test_mode=$2 AND NOT legacy", key, a.isSandbox()))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("format") == "json" {
		respond(w, 200, map[string]string{"status": o.Status})
		return
	}
	origin := ""
	reason := "ready"
	if o.Status != "completed" {
		reason = "payment_not_completed"
	} else if o.Source != "web" {
		reason = "not_web_checkout"
	} else if o.Origin == "" {
		reason = "origin_missing"
	} else if !a.websiteExists(r.Context(), o.Origin) {
		reason = "origin_not_allowed_or_unavailable"
	} else {
		origin = o.Origin
		if o.Email == "" {
			reason = "email_missing"
		}
	}
	a.page(w, "receipt", map[string]any{"Order": o, "Origin": origin, "NotifyReason": reason})
}

func (a *app) legacyReceipt(w http.ResponseWriter, r *http.Request) {
	a.showLegacyReceipt(w, r, r.PathValue("id"))
}

func (a *app) showLegacyReceipt(w http.ResponseWriter, r *http.Request, rawID string) {
	id, err := strconv.ParseInt(rawID, 10, 64)
	key := r.URL.Query().Get("key")
	if err != nil || id <= 0 || len(key) < 12 || len(key) > 128 {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256([]byte(key))
	o, err := scanOrder(a.db.QueryRowContext(r.Context(), "SELECT "+orderFields+" FROM orders WHERE id=$1 AND legacy AND legacy_key_hash=$2 AND status='completed'", id, hex.EncodeToString(sum[:])))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a.page(w, "receipt", map[string]any{"Order": o})
}

func (a *app) stripeReturn(w http.ResponseWriter, r *http.Request) {
	key, id := r.URL.Query().Get("key"), r.URL.Query().Get("session_id")
	if !keyRE.MatchString(key) || !strings.HasPrefix(id, "cs_") {
		http.NotFound(w, r)
		return
	}
	var matched int
	err := a.db.QueryRowContext(r.Context(), "SELECT 1 FROM orders WHERE checkout_key=$1 AND stripe_session=$2 AND test_mode=$3 AND NOT legacy", key, id, a.isSandbox()).Scan(&matched)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, a.receiptURL(key), http.StatusSeeOther)
}

func validStripeSignature(header, secret string, body []byte, now time.Time) bool {
	var stamp string
	var signatures []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			stamp = v
		case "v1":
			signatures = append(signatures, v)
		}
	}
	ts, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || ts < now.Unix()-300 || ts > now.Unix()+300 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	for _, s := range signatures {
		got, err := hex.DecodeString(s)
		if err == nil && hmac.Equal(got, mac.Sum(nil)) {
			return true
		}
	}
	return false
}

func (a *app) webhook(w http.ResponseWriter, r *http.Request) {
	if !a.ready() {
		http.Error(w, "Payment webhooks are being configured", 503)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil || !validStripeSignature(r.Header.Get("Stripe-Signature"), a.stripeSecret, body, time.Now()) {
		http.Error(w, "Invalid Stripe signature", 400)
		return
	}
	var e struct {
		ID, Type string
		LiveMode bool
		Data     struct{ Object json.RawMessage }
	}
	if json.Unmarshal(body, &e) != nil || !strings.HasPrefix(e.ID, "evt_") || e.LiveMode != strings.Contains(a.stripeKey, "_live_") {
		http.Error(w, "Invalid Stripe event", 400)
		return
	}
	ctx := r.Context()
	var seen bool
	if err = a.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM events WHERE id=$1)", e.ID).Scan(&seen); err != nil {
		http.Error(w, "Event storage unavailable", 503)
		return
	}
	if seen {
		w.WriteHeader(204)
		return
	}
	switch e.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
		var s stripeSession
		if err = json.Unmarshal(e.Data.Object, &s); err == nil && s.Mode == "payment" && s.PaymentStatus == "paid" {
			err = a.finishOneTime(ctx, s)
		}
	case "checkout.session.async_payment_failed", "checkout.session.expired":
		var s stripeSession
		if err = json.Unmarshal(e.Data.Object, &s); err == nil {
			_, err = a.db.ExecContext(ctx, "UPDATE orders SET status='failed' WHERE stripe_session=$1 AND status='pending' AND NOT legacy", s.ID)
		}
	case "invoice.paid":
		// Stripe limits the number of webhook API versions per account. Read
		// the invoice in our pinned client version even when the event shape
		// differs, then apply the usual order and amount checks.
		var ref struct{ ID string }
		if err = json.Unmarshal(e.Data.Object, &ref); err == nil && strings.HasPrefix(ref.ID, "in_") {
			var inv stripeInvoice
			if err = a.stripe(ctx, "GET", "invoices/"+url.PathEscape(ref.ID), nil, "", &inv); err == nil && inv.Subscription != "" {
				err = a.finishInvoice(ctx, inv)
			}
		}
	case "customer.subscription.updated", "customer.subscription.deleted":
		var s stripeSubscription
		if err = json.Unmarshal(e.Data.Object, &s); err == nil {
			var current stripeSubscription
			if err = a.stripe(ctx, "GET", "subscriptions/"+url.PathEscape(s.ID), nil, "", &current); err == nil {
				err = a.updateSubscription(ctx, current)
			}
		}
	case "refund.created", "refund.updated", "refund.failed", "charge.refund.updated":
		err = a.handleRefundEvent(ctx, e.Data.Object)
	}
	if err == nil {
		_, err = a.db.ExecContext(ctx, "INSERT INTO events(id,event_type) VALUES($1,$2) ON CONFLICT DO NOTHING", e.ID, e.Type)
	}
	if err != nil {
		log.Printf("Stripe event %s (%s): %v", e.ID, e.Type, err)
		http.Error(w, "Retry event processing", 503)
		return
	}
	w.WriteHeader(204)
}

func (a *app) finishOneTime(ctx context.Context, s stripeSession) error {
	id, _ := strconv.ParseInt(s.Metadata["gopay_order"], 10, 64)
	if id == 0 || s.Mode != "payment" || s.PaymentStatus != "paid" || s.PaymentIntent == "" {
		return nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	o, err := scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND test_mode=$2 AND NOT legacy FOR UPDATE", id, a.isSandbox()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if (o.Method != "" && o.Method != "stripe") || o.Period != "" || o.Amount != s.AmountTotal || o.Currency != s.Currency || (o.Session != "" && o.Session != s.ID) {
		return errors.New("payment does not match order")
	}
	if o.Status == "completed" {
		return nil
	}
	if _, err = tx.ExecContext(ctx, "UPDATE orders SET stripe_session=$2,stripe_payment=$3,status='completed',payment_method='stripe',paid_at=now() WHERE id=$1", o.ID, s.ID, s.PaymentIntent); err != nil {
		return err
	}
	if err = enqueueDeliveries(ctx, tx, o); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) finishInvoice(ctx context.Context, inv stripeInvoice) error {
	id, _ := strconv.ParseInt(inv.SubscriptionDetails.Metadata["gopay_order"], 10, 64)
	migratedID, _ := strconv.ParseInt(inv.SubscriptionDetails.Metadata["gopay_legacy_subscription"], 10, 64)
	if (id == 0 && (migratedID == 0 || !a.isSandbox())) || inv.Status != "paid" || inv.AmountPaid == 0 || inv.PaymentIntent == "" {
		return nil
	}
	initial := inv.BillingReason == "subscription_create" && migratedID == 0
	if inv.BillingReason != "subscription_create" && inv.BillingReason != "subscription_cycle" {
		return nil
	}
	var sub stripeSubscription
	if err := a.stripe(ctx, "GET", "subscriptions/"+url.PathEscape(inv.Subscription), nil, "", &sub); err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var o order
	var migration plan
	var migrationCurrency string
	if migratedID != 0 {
		err = tx.QueryRowContext(ctx, "SELECT initial_order_id,migration_amount,migration_currency,migration_period,migration_interval FROM subscriptions WHERE id=$1 AND stripe_schedule IS NOT NULL AND stripe_customer=$2 AND (stripe_id IS NULL OR stripe_id=$3) FOR UPDATE", migratedID, inv.Customer, inv.Subscription).Scan(&id, &migration.Amount, &migrationCurrency, &migration.Period, &migration.Interval)
		if err == nil {
			o, err = scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND legacy AND test_mode FOR UPDATE", id))
			o.Amount, o.Currency, o.Period, o.Interval = migration.Amount, migrationCurrency, migration.Period, migration.Interval
		}
	} else {
		o, err = scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND test_mode=$2 AND NOT legacy FOR UPDATE", id, a.isSandbox()))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if o.Method != "" && o.Method != "stripe" {
		return errors.New("subscription does not match payment provider")
	}
	if !invoiceAmountMatches(o, inv, initial) {
		return errors.New("invoice does not match order")
	}
	if migratedID != 0 {
		o.SubscriptionID = migratedID
		_, err = tx.ExecContext(ctx, "UPDATE subscriptions SET stripe_id=$2,status=$3,next_payment=$4,cancel_at_period_end=$5,legacy=false WHERE id=$1", migratedID, inv.Subscription, sub.Status, periodEnd(sub), sub.CancelAtPeriodEnd)
	} else {
		err = tx.QueryRowContext(ctx, "INSERT INTO subscriptions(initial_order_id,stripe_id,stripe_customer,status,next_payment,cancel_at_period_end) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(stripe_id) DO UPDATE SET status=EXCLUDED.status,next_payment=EXCLUDED.next_payment,cancel_at_period_end=EXCLUDED.cancel_at_period_end RETURNING id", id, inv.Subscription, inv.Customer, sub.Status, periodEnd(sub), sub.CancelAtPeriodEnd).Scan(&o.SubscriptionID)
	}
	if err != nil {
		return err
	}
	if initial {
		if o.Status == "completed" {
			if o.Invoice != inv.ID {
				return errors.New("initial order has a different invoice")
			}
			return tx.Commit()
		}
		_, err = tx.ExecContext(ctx, "UPDATE orders SET stripe_payment=$2,stripe_invoice=$3,status='completed',payment_method='stripe',paid_at=now(),subscription_id=$4 WHERE id=$1", id, inv.PaymentIntent, inv.ID, o.SubscriptionID)
	} else {
		err = tx.QueryRowContext(ctx, "INSERT INTO orders(checkout_key,product_id,product_slug,product_name,image,amount,currency,source,email,user_id,device_id,origin,external_checkout_id,scheme,period,interval_count,status,stripe_payment,stripe_invoice,payment_method,subscription_id,renewal,paid_at,test_mode,allow_test_entitlements,api_client_id,buyer_region,detected_region,catalog_product_code) SELECT $1,coalesce(product_id,(SELECT p.id FROM products p WHERE p.slug=product_slug)),product_slug,product_name,image,$6,$7,source,email,user_id,device_id,origin,CASE WHEN api_client_id IS NULL THEN external_checkout_id ELSE '~'||external_checkout_id||'|'||$3 END,scheme,$8,$9,'completed',$2,$3,'stripe',$4,true,now(),test_mode,(test_mode AND allow_test_entitlements),api_client_id,buyer_region,detected_region,catalog_product_code FROM orders WHERE id=$5 ON CONFLICT(stripe_invoice) DO NOTHING RETURNING id", token(), inv.PaymentIntent, inv.ID, o.SubscriptionID, id, inv.AmountPaid, o.Currency, o.Period, o.Interval).Scan(&o.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return tx.Commit()
		}
	}
	if err != nil {
		return err
	}
	o.Amount = inv.AmountPaid
	if err = enqueueDeliveries(ctx, tx, o); err != nil {
		return err
	}
	return tx.Commit()
}

func periodEnd(s stripeSubscription) any {
	if s.CurrentPeriodEnd <= 0 {
		return nil
	}
	return time.Unix(s.CurrentPeriodEnd, 0).UTC()
}

func (a *app) updateSubscription(ctx context.Context, s stripeSubscription) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `UPDATE subscriptions SET status=$2,next_payment=$3,cancel_at_period_end=$4
		WHERE stripe_id=$1 AND (status IS DISTINCT FROM $2 OR next_payment IS DISTINCT FROM $3 OR cancel_at_period_end IS DISTINCT FROM $4)
		RETURNING id`, s.ID, s.Status, periodEnd(s), s.CancelAtPeriodEnd).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = enqueueSubscriptionSync(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}
