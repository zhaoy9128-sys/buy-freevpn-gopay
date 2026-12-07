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
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type subscriptionCancelRequest struct {
	RequestID      string `json:"request_id"`
	SubscriptionID int64  `json:"subscription_id"`
	User           struct {
		UserID   string `json:"userid"`
		Email    string `json:"email"`
		DeviceID string `json:"device_id"`
	} `json:"user"`
}

var errAmbiguousSubscription = errors.New("multiple subscriptions match this buyer")
var errCancellationRequestReused = errors.New("cancellation request ID belongs to another buyer")
var errCancellationLogin = errors.New("user login is invalid or expired")
var errCancellationIdentity = errors.New("buyer does not match logged-in user")

func (a *app) verifyCancellationLogin(r *http.Request, req subscriptionCancelRequest) error {
	authorization := r.Header.Get("Authorization")
	if authorization == "" || len(authorization) > 4096 || strings.ContainsAny(authorization, "\r\n") {
		return errCancellationLogin
	}
	base := normalOrigin(os.Getenv("GOPAY_V3_ORIGIN"))
	if base == "" {
		return errors.New("user verification is unavailable")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	profileRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v3/user/profile", nil)
	if err != nil {
		return err
	}
	profileRequest.Header.Set("Authorization", authorization)
	profileRequest.Header.Set("Accept", "application/json")
	client := *a.hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(profileRequest)
	if err != nil {
		return errors.New("user verification is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return errCancellationLogin
	}
	if response.StatusCode != http.StatusOK {
		return errors.New("user verification is unavailable")
	}
	var profile struct {
		Code *int `json:"code"`
		Data struct {
			ID       json.Number `json:"id"`
			Email    string      `json:"email"`
			DeviceID string      `json:"device_id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&profile) != nil {
		return errors.New("invalid user verification response")
	}
	id, err := profile.Data.ID.Int64()
	if err != nil || id < 1 || profile.Code == nil || *profile.Code != 0 {
		return errCancellationLogin
	}
	email := strings.ToLower(cleanEmail(profile.Data.Email))
	if req.User.UserID != "" && req.User.UserID != strconv.FormatInt(id, 10) {
		return errCancellationIdentity
	}
	if req.User.Email != "" && req.User.Email != email {
		return errCancellationIdentity
	}
	if req.User.DeviceID != "" && req.User.DeviceID != strings.ToLower(profile.Data.DeviceID) && email != req.User.DeviceID+"@apple.com" {
		return errCancellationIdentity
	}
	return nil
}

// Match the same buyer fields for explicit IDs and identity-only requests.
const subscriptionBuyerMatch = `
	AND ($2='' OR EXISTS(SELECT 1 FROM orders o WHERE (o.subscription_id=s.id OR o.id=s.initial_order_id) AND o.user_id=$2))
	AND ($3='' OR EXISTS(SELECT 1 FROM orders o WHERE (o.subscription_id=s.id OR o.id=s.initial_order_id)
		AND (lower(o.email)=$3 OR (o.source='app' AND o.device_id<>'' AND lower(o.device_id || '@apple.com')=$3))))
	AND ($4='' OR EXISTS(SELECT 1 FROM orders o WHERE (o.subscription_id=s.id OR o.id=s.initial_order_id)
		AND (lower(o.device_id)=$4 OR (o.device_id='' AND lower(o.email)=$4 || '@apple.com'))))`

func (a *app) resolveCancellationSubscription(ctx context.Context, req subscriptionCancelRequest, testMode bool) (int64, error) {
	var id int64
	var matches bool
	var candidateCount int
	// A retry stays attached to the originally selected subscription, even if it has since ended.
	err := a.db.QueryRowContext(ctx, `
		WITH candidates AS (
			SELECT s.id FROM subscriptions s JOIN orders initial ON initial.id=s.initial_order_id
			WHERE NOT s.legacy AND initial.test_mode=$5 AND s.stripe_id IS NOT NULL
			AND s.status IN ('active','trialing','past_due')`+subscriptionBuyerMatch+`
			ORDER BY s.id LIMIT 2
		), saved AS (
			INSERT INTO subscription_cancel_targets(request_id,subscription_id,user_id,email,device_id)
			SELECT $1,min(id),$2,$3,$4 FROM candidates HAVING count(*)=1
			ON CONFLICT(request_id) DO UPDATE SET request_id=EXCLUDED.request_id
			RETURNING subscription_id,user_id,email,device_id
		), target AS (
			SELECT * FROM saved
			UNION ALL
			SELECT subscription_id,user_id,email,device_id FROM subscription_cancel_targets
			WHERE request_id=$1 AND NOT EXISTS(SELECT 1 FROM saved)
		)
		SELECT coalesce((SELECT subscription_id FROM target),0),
		       coalesce((SELECT user_id=$2 AND email=$3 AND device_id=$4 FROM target),false),
		       (SELECT count(*) FROM candidates)`, req.RequestID, req.User.UserID, req.User.Email, req.User.DeviceID, testMode).Scan(&id, &matches, &candidateCount)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		if candidateCount > 1 {
			return 0, errAmbiguousSubscription
		}
		return 0, sql.ErrNoRows
	}
	if !matches {
		return 0, errCancellationRequestReused
	}
	return id, nil
}

type subscriptionSyncPayload struct {
	Event     string `json:"event"`
	RequestID string `json:"request_id"`
	Time      string `json:"time"`
	Site      struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"site"`
	Subscription struct {
		ID                int64  `json:"subscription_id"`
		Status            string `json:"status"`
		CancelAtPeriodEnd bool   `json:"cancel_at_period_end"`
		EffectiveAt       string `json:"effective_at,omitempty"`
	} `json:"subscription"`
	User struct {
		UserID   string `json:"userid"`
		Email    string `json:"email"`
		DeviceID string `json:"device_id"`
	} `json:"user"`
	TestMode              bool `json:"test_mode"`
	AllowTestEntitlements bool `json:"allow_test_entitlements"`
}

func enqueueSubscriptionSync(ctx context.Context, tx *sql.Tx, subscriptionID int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO subscription_syncs(subscription_id) VALUES($1)
		ON CONFLICT(subscription_id) DO UPDATE SET
			version=subscription_syncs.version+1,
			status='queued',attempts=0,next_at=now(),last_result='',updated_at=now()`, subscriptionID)
	return err
}

func middlewareCredentialsMatch(r *http.Request) bool {
	appID, token := os.Getenv("GOPAY_V3_APP_ID"), os.Getenv("GOPAY_V3_TOKEN")
	gotID, gotToken := r.Header.Get("X-App-Id"), r.Header.Get("X-App-Token")
	return appID != "" && token != "" && subtle.ConstantTimeCompare([]byte(gotID), []byte(appID)) == 1 && subtle.ConstantTimeCompare([]byte(gotToken), []byte(token)) == 1
}

func (a *app) cancelSubscriptionAPI(w http.ResponseWriter, r *http.Request) {
	serverAuthenticated := middlewareCredentialsMatch(r)
	if !serverAuthenticated && r.Header.Get("Authorization") == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req subscriptionCancelRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&req); err != nil || !validateSubscriptionCancelRequest(req) {
		http.Error(w, "Invalid cancellation request", http.StatusBadRequest)
		return
	}
	req.User.Email = strings.ToLower(strings.TrimSpace(req.User.Email))
	req.User.DeviceID = strings.ToLower(req.User.DeviceID)
	if !serverAuthenticated {
		err := a.verifyCancellationLogin(r, req)
		switch {
		case errors.Is(err, errCancellationLogin):
			http.Error(w, "User login is invalid or expired", http.StatusUnauthorized)
			return
		case errors.Is(err, errCancellationIdentity):
			http.Error(w, "Buyer does not match logged-in user", http.StatusForbidden)
			return
		case err != nil:
			http.Error(w, "User verification is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if req.RequestID == "" {
		req.RequestID = token()
	}
	if req.SubscriptionID == 0 {
		var err error
		// The wrapper selects the configured Stripe mode, except on the sandbox route.
		req.SubscriptionID, err = a.resolveCancellationSubscription(r.Context(), req, a.isSandbox())
		switch {
		case errors.Is(err, errAmbiguousSubscription):
			http.Error(w, "Multiple subscriptions match this buyer. Provide subscription_id.", http.StatusConflict)
			return
		case errors.Is(err, errCancellationRequestReused):
			http.Error(w, "Request ID already belongs to another buyer", http.StatusConflict)
			return
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "Subscription not found", http.StatusNotFound)
			return
		case err != nil:
			http.Error(w, "Subscription lookup failed", http.StatusServiceUnavailable)
			return
		}
	}
	var testMode bool
	err := a.db.QueryRowContext(r.Context(), `
		SELECT o.test_mode FROM subscriptions s
		JOIN orders o ON o.id=s.initial_order_id
		WHERE s.id=$1 AND NOT s.legacy`, req.SubscriptionID).Scan(&testMode)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Subscription not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Subscription lookup failed", http.StatusServiceUnavailable)
		return
	}
	var owned bool
	err = a.db.QueryRowContext(r.Context(), `
		SELECT EXISTS(
			SELECT 1 FROM subscriptions s WHERE s.id=$1 AND NOT s.legacy`+subscriptionBuyerMatch+`
		)`, req.SubscriptionID, req.User.UserID, req.User.Email, req.User.DeviceID).Scan(&owned)
	if err != nil {
		http.Error(w, "Subscription ownership check failed", http.StatusServiceUnavailable)
		return
	}
	if !owned {
		http.Error(w, "Subscription does not belong to this user", http.StatusForbidden)
		return
	}
	if a.prefix != "" && !testMode {
		http.Error(w, "Production subscription cannot be changed from sandbox", http.StatusNotFound)
		return
	}
	cfg, err := a.loadPaymentConfig(r.Context())
	if err != nil {
		http.Error(w, "Payment configuration unavailable", http.StatusServiceUnavailable)
		return
	}
	mode := "live"
	if testMode {
		mode = "test"
	}
	credentials, ok := cfg.Credentials[mode]
	if !ok {
		http.Error(w, "Stripe credentials unavailable", http.StatusServiceUnavailable)
		return
	}
	snapshot := *a
	snapshot.stripeKey, snapshot.stripeSecret = credentials.Key, credentials.Webhook
	if !snapshot.ready() {
		http.Error(w, "Stripe cancellation is not enabled", http.StatusServiceUnavailable)
		return
	}
	result, err := snapshot.cancelSubscriptionForOwner(r.Context(), req.SubscriptionID, req.RequestID)
	if err != nil {
		log.Printf("middleware subscription cancellation %d request %s: %v", req.SubscriptionID, req.RequestID, err)
		http.Error(w, "Stripe cancellation could not be confirmed", http.StatusBadGateway)
		return
	}
	respond(w, http.StatusOK, map[string]any{
		"success": true,
		"data": map[string]any{
			"processed": true, "duplicate": result.AlreadyRequested,
			"request_id": req.RequestID, "subscription_id": req.SubscriptionID,
			"status": result.Status, "cancel_at_period_end": result.CancelAtPeriodEnd,
			"effective_at": result.EffectiveAt,
		},
	})
}

type subscriptionCancelResult struct {
	Status            string
	CancelAtPeriodEnd bool
	EffectiveAt       string
	AlreadyRequested  bool
}

func (a *app) cancelSubscriptionForOwner(ctx context.Context, id int64, requestID string) (subscriptionCancelResult, error) {
	var result subscriptionCancelResult
	var stripeID string
	var currentStatus string
	var alreadyCanceling bool
	err := a.db.QueryRowContext(ctx, `
		SELECT stripe_id,status,cancel_at_period_end
		FROM subscriptions WHERE id=$1 AND NOT legacy`, id).Scan(&stripeID, &currentStatus, &alreadyCanceling)
	if err != nil {
		return result, err
	}
	if stripeID == "" {
		return result, errors.New("subscription has no Stripe ID")
	}
	if currentStatus == "canceled" || currentStatus == "cancelled" {
		return subscriptionCancelResult{Status: currentStatus, CancelAtPeriodEnd: false, AlreadyRequested: true}, nil
	}
	if currentStatus != "active" && currentStatus != "trialing" && currentStatus != "past_due" {
		return result, errors.New("subscription is not cancellable")
	}
	var s stripeSubscription
	if alreadyCanceling {
		err = a.stripe(ctx, http.MethodGet, "subscriptions/"+url.PathEscape(stripeID), nil, "", &s)
	} else {
		err = a.stripe(ctx, http.MethodPost, "subscriptions/"+url.PathEscape(stripeID), url.Values{"cancel_at_period_end": {"true"}}, "gopay-cancel-"+strconv.FormatInt(id, 10), &s)
	}
	if err != nil {
		return result, err
	}
	if !s.CancelAtPeriodEnd && s.Status != "canceled" && s.Status != "cancelled" {
		return result, errors.New("Stripe did not schedule subscription cancellation")
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	var subscriptionID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE subscriptions SET cancel_at_period_end=$2,status=$3,next_payment=$4
		WHERE id=$1 AND NOT legacy RETURNING id`, id, s.CancelAtPeriodEnd, s.Status, periodEnd(s)).Scan(&subscriptionID)
	if err != nil {
		return result, err
	}
	if err = enqueueSubscriptionSync(ctx, tx, subscriptionID); err != nil {
		return result, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit(action,detail) VALUES($1,$2)", "cancel subscription at period end", fmt.Sprintf("%d request %s", id, requestID)); err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	effectiveAt := ""
	if end := periodEnd(s); end != nil {
		if value, ok := end.(time.Time); ok {
			effectiveAt = value.UTC().Format(time.RFC3339)
		}
	}
	return subscriptionCancelResult{Status: s.Status, CancelAtPeriodEnd: s.CancelAtPeriodEnd, EffectiveAt: effectiveAt, AlreadyRequested: alreadyCanceling}, nil
}

func subscriptionSyncLabel(status string) string {
	switch status {
	case "queued":
		return "等待通知中台"
	case "sending":
		return "通知中台中"
	case "processed":
		return "中台已确认"
	case "failed":
		return "中台通知失败"
	default:
		return "未通知"
	}
}

func subscriptionSyncTone(status string) string {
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

func validateSubscriptionCancelRequest(req subscriptionCancelRequest) bool {
	if req.SubscriptionID < 0 || (req.RequestID != "" && (len(req.RequestID) < 8 || len(req.RequestID) > 128 || !idRE.MatchString(req.RequestID))) {
		return false
	}
	if req.User.UserID != "" && (req.User.UserID == "0" || !idRE.MatchString(req.User.UserID)) {
		return false
	}
	if req.User.Email != "" && cleanEmail(req.User.Email) == "" {
		return false
	}
	if req.User.DeviceID != "" && !deviceRE.MatchString(strings.ToLower(req.User.DeviceID)) {
		return false
	}
	return req.User.Email != "" || req.User.DeviceID != "" || (req.SubscriptionID > 0 && req.User.UserID != "")
}

func (a *app) retrySubscriptionSync(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "Invalid subscription", http.StatusBadRequest)
		return
	}
	a.mutate(w, r, "retry subscription sync", strconv.FormatInt(id, 10), `
		UPDATE subscription_syncs SET status='queued',attempts=0,next_at=now(),last_result='',updated_at=now()
		WHERE subscription_id=$1 AND status='failed'`, id)
}

func (a *app) runSubscriptionSyncs() {
	for {
		if !a.syncNextSubscription() {
			time.Sleep(time.Second)
		}
	}
}

func (a *app) syncNextSubscription() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	var id, version int64
	var attempt int
	err := a.db.QueryRowContext(ctx, `
		WITH next AS (
			SELECT subscription_id FROM subscription_syncs
			WHERE status IN ('queued','sending') AND next_at<=now()
			ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE subscription_syncs q SET attempts=q.attempts+1,status='sending',next_at=now()+interval '45 seconds'
		FROM next WHERE q.subscription_id=next.subscription_id
		RETURNING q.subscription_id,q.version,q.attempts`).Scan(&id, &version, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		log.Print("subscription sync storage: ", err)
		return false
	}
	result, err := a.sendSubscriptionStatus(ctx, id, version)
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
	if _, err = a.db.ExecContext(saveCtx, `
		UPDATE subscription_syncs SET status=$4,last_result=$5,
			last_synced_at=CASE WHEN $4='processed' THEN now() ELSE last_synced_at END,
			next_at=now()+make_interval(secs => $6)
		WHERE subscription_id=$1 AND version=$2 AND attempts=$3`, id, version, attempt, status, result, float64(delay)); err != nil {
		log.Print("record subscription sync result: ", err)
	}
	return true
}

func (a *app) sendSubscriptionStatus(ctx context.Context, id, version int64) (string, error) {
	var p subscriptionSyncPayload
	var buyer order
	var next sql.NullTime
	err := a.db.QueryRowContext(ctx, `
		SELECT s.status,s.cancel_at_period_end,s.next_payment,o.user_id,o.source,o.email,o.device_id,o.test_mode,o.allow_test_entitlements
		FROM subscriptions s JOIN orders o ON o.id=s.initial_order_id
		WHERE s.id=$1 AND NOT s.legacy`, id).Scan(
		&p.Subscription.Status, &p.Subscription.CancelAtPeriodEnd, &next,
		&p.User.UserID, &buyer.Source, &buyer.Email, &buyer.Device, &p.TestMode, &buyer.AllowTestEntitlements)
	if err != nil {
		return "", err
	}
	buyer.TestMode = p.TestMode
	p.AllowTestEntitlements = buyer.allowsTestEntitlements()
	p.User.Email, p.User.DeviceID = buyer.MiddlewareBillingEmail(), buyer.Device
	p.Event = "woocommerce_subscription_updated"
	p.RequestID = fmt.Sprintf("%s/subscription/%d/%d", a.base, id, version)
	p.Time = time.Now().UTC().Format("2006-01-02 15:04:05")
	p.Site.Name = os.Getenv("GOPAY_SITE_NAME")
	if p.Site.Name == "" {
		p.Site.Name = "Buy VPN"
	}
	p.Site.URL = a.base + "/"
	p.Subscription.ID = id
	if next.Valid && p.Subscription.CancelAtPeriodEnd {
		p.Subscription.EffectiveAt = next.Time.UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	base := normalOrigin(os.Getenv("GOPAY_V3_ORIGIN"))
	appID, secret := os.Getenv("GOPAY_V3_APP_ID"), os.Getenv("GOPAY_V3_TOKEN")
	if base == "" || appID == "" || secret == "" {
		return "", errors.New("middleware endpoint or credentials are missing")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v3/application/woocommerce/subscription/status", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-App-Id", appID)
	req.Header.Set("X-App-Token", secret)
	req.Header.Set("Idempotency-Key", p.RequestID)
	resp, err := a.hc.Do(req)
	if err != nil {
		return "", errors.New("subscription notification network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("subscription notification HTTP %d", resp.StatusCode)
	}
	var ack struct {
		Success bool `json:"success"`
		Data    struct {
			Processed bool `json:"processed"`
			Duplicate bool `json:"duplicate"`
		} `json:"data"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ack); err != nil {
		return "", errors.New("invalid subscription confirmation response")
	}
	if !ack.Data.Processed && !ack.Data.Duplicate {
		return "", errors.New("middleware did not confirm subscription update")
	}
	if ack.Data.Duplicate {
		return "confirmed duplicate", nil
	}
	return "confirmed", nil
}
