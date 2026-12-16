package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func testBatchCancellationAndPurchaseRules(t *testing.T, a *app) {
	t.Helper()
	ctx := context.Background()
	var productID int64
	if err := a.db.QueryRow("SELECT id FROM products WHERE slug='policy-test'").Scan(&productID); err != nil {
		t.Fatal(err)
	}
	makeOrder := func(email string) order {
		return order{Key: token(), ProductID: productID, Slug: "policy-test", Name: "Policy test", Currency: "usd", Amount: 699, Source: "web", Email: email, Period: "month", Interval: 1, Scheme: "month-policy"}
	}
	first := makeOrder("concurrent-device@apple.com")
	const requests = 8
	results := make(chan error, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() { defer wg.Done(); o := first; o.Key = token(); results <- a.reserveOrder(ctx, o, true) }()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, errDuplicateSubscription) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent checkout reservations created %d orders", winners)
	}
	appOrder := first
	appOrder.Key = token()
	appOrder.Source = "app"
	appOrder.Device = "concurrent-device"
	appOrder.Email = ""
	if err := a.reserveOrder(ctx, appOrder, true); err != nil {
		t.Fatal("a different checkout identity could not reserve its own pending order", err)
	}
	if _, err := a.db.Exec("UPDATE orders SET status='failed' WHERE checkout_key=$1", appOrder.Key); err != nil {
		t.Fatal(err)
	}
	pendingStripe := makeOrder("pending-retry@example.com")
	pendingStripe.Method = "stripe"
	if err := a.reserveOrder(ctx, pendingStripe, true); err != nil {
		t.Fatal("initial Stripe subscription checkout could not be reserved", err)
	}
	stripeRetry := pendingStripe
	stripeRetry.Key = token()
	var retryErr *pendingSubscriptionError
	if err := a.reserveOrder(ctx, stripeRetry, true); !errors.As(err, &retryErr) || retryErr.Key != pendingStripe.Key {
		t.Fatal("a pending Stripe retry should reuse its original checkout", err)
	}
	pendingYooMoney := pendingStripe
	pendingYooMoney.Key, pendingYooMoney.Method = token(), "dukpay"
	if err := a.reserveOrder(ctx, pendingYooMoney, true); err != nil {
		t.Fatal("an unopened payment channel could not create its own pending checkout", err)
	}
	yooRetry := pendingYooMoney
	yooRetry.Key = token()
	if err := a.reserveOrder(ctx, yooRetry, true); !errors.As(err, &retryErr) || retryErr.Key != pendingYooMoney.Key {
		t.Fatal("a pending YooMoney retry should reuse its original checkout", err)
	}
	quarterly := pendingStripe
	quarterly.Key, quarterly.Scheme, quarterly.Interval = token(), "quarter-policy", 3
	if err := a.reserveOrder(ctx, quarterly, true); err != nil {
		t.Fatal("changing the selected billing cycle reused an unrelated pending order", err)
	}
	if _, err := a.db.Exec(`WITH activated AS (
		INSERT INTO subscriptions(initial_order_id,stripe_id,status)
		SELECT id,'sub_pending_guard','active' FROM orders WHERE checkout_key=$1 RETURNING id,initial_order_id)
		UPDATE orders o SET status='completed',subscription_id=a.id FROM activated a WHERE o.id=a.initial_order_id`, pendingStripe.Key); err != nil {
		t.Fatal(err)
	}
	yooRetry.Key = token()
	retryErr = nil
	if err := a.reserveOrder(ctx, yooRetry, true); !errors.Is(err, errDuplicateSubscription) || errors.As(err, &retryErr) {
		t.Fatal("a pending order bypassed an already active subscription", err)
	}
	var existingKey string
	if err := a.db.QueryRow("SELECT checkout_key FROM orders WHERE email=$1", first.Email).Scan(&existingKey); err != nil {
		t.Fatal(err)
	}
	first.Key = existingKey
	if err := a.reserveOrder(ctx, first, true); err != nil {
		t.Fatal("same checkout retry must be idempotent", err)
	}
	oneTime := first
	oneTime.Key = token()
	oneTime.Period = ""
	oneTime.Scheme = ""
	if err := a.reserveOrder(ctx, oneTime, true); err != nil {
		t.Fatal("one-time purchase was blocked", err)
	}
	otherMode := first
	otherMode.Key = token()
	if err := a.reserveOrder(ctx, otherMode, false); err != nil {
		t.Fatal("sandbox reservation blocked formal purchase", err)
	}
	if _, err := a.db.Exec("UPDATE orders SET status='failed' WHERE checkout_key=$1", first.Key); err != nil {
		t.Fatal(err)
	}
	first.Key = token()
	if err := a.reserveOrder(ctx, first, true); err != nil {
		t.Fatal("failed checkout should release reservation", err)
	}
	var firstID int64
	if err := a.db.QueryRow("SELECT id FROM orders WHERE checkout_key=$1", first.Key).Scan(&firstID); err != nil {
		t.Fatal(err)
	}
	var activeID int64
	if err := a.db.QueryRow("INSERT INTO subscriptions(initial_order_id,stripe_id,status,cancel_at_period_end) VALUES($1,'sub_duplicate_guard','active',true) RETURNING id", firstID).Scan(&activeID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE orders SET status='completed',subscription_id=$2 WHERE id=$1", firstID, activeID); err != nil {
		t.Fatal(err)
	}
	appOrder.Key = token()
	if err := a.reserveOrder(ctx, appOrder, true); !errors.Is(err, errDuplicateSubscription) {
		t.Fatal("active subscription scheduled to end still must block duplication", err)
	}
	if _, err := a.db.Exec("UPDATE subscriptions SET status='canceled' WHERE id=$1", activeID); err != nil {
		t.Fatal(err)
	}
	if err := a.reserveOrder(ctx, appOrder, true); err != nil {
		t.Fatal("ended subscription should permit a new purchase", err)
	}

	// Batch cancellation operates only on the authenticated buyer in the selected mode.
	var ids []int64
	seedSubscription := func(email, stripe string, test bool) int64 {
		t.Helper()
		o := makeOrder(email)
		// Reproduce historic duplicates that existed before the checkout guard.
		var orderID, id int64
		err := a.db.QueryRow(`INSERT INTO orders(checkout_key,product_id,product_slug,product_name,amount,currency,source,email,period,interval_count,status,test_mode)
			VALUES($1,$2,'policy-test','Policy test',699,'usd','web',$3,'month',1,'completed',$4) RETURNING id`, o.Key, productID, email, test).Scan(&orderID)
		if err != nil {
			t.Fatal(err)
		}
		if err = a.db.QueryRow("INSERT INTO subscriptions(initial_order_id,stripe_id,status) VALUES($1,$2,'active') RETURNING id", orderID, stripe).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err = a.db.Exec("UPDATE orders SET subscription_id=$2 WHERE id=$1", orderID, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, stripe := range []string{"sub_batch_a", "sub_batch_b", "sub_batch_c"} {
		ids = append(ids, seedSubscription("batch-device@apple.com", stripe, true))
	}
	otherID := seedSubscription("other-user@example.com", "sub_batch_other", true)
	liveID := seedSubscription("batch-device@apple.com", "sub_batch_live", false)
	mu := sync.Mutex{}
	canceled := map[string]bool{}
	failOne := true
	testApp := *a
	testApp.stripeKey = "sk_test_" + strings.Repeat("x", 24)
	testApp.hc = &http.Client{Transport: refundTestTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"code":0,"data":{"id":88,"email":"batch-device@apple.com","device_id":"batch-device"}}`
		status := 200
		if r.URL.Host == "api.stripe.com" {
			stripe := strings.TrimPrefix(r.URL.Path, "/v1/subscriptions/")
			mu.Lock()
			if stripe == "sub_batch_b" && failOne {
				status = 502
				body = `{}`
			} else {
				if r.Method == "POST" {
					if err := r.ParseForm(); err != nil || r.PostForm.Get("cancel_at_period_end") != "true" {
						t.Error("cancellation must preserve the paid period")
					}
					canceled[stripe] = true
				}
				body = `{"id":"` + stripe + `","status":"active","cancel_at_period_end":true,"current_period_end":1800000000}`
			}
			mu.Unlock()
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	call := func(requestID string, subID int64, email string) *httptest.ResponseRecorder {
		t.Helper()
		user := `"device_id":"batch-device"`
		if email != "" {
			user = `"email":"` + email + `"`
		}
		r := httptest.NewRequest("POST", "/api/v3/application/woocommerce/subscription/cancel", strings.NewReader(`{"request_id":"`+requestID+`","subscription_id":`+strconv.FormatInt(subID, 10)+`,"user":{`+user+`}}`))
		r.Header.Set("Authorization", "test-user-login")
		w := httptest.NewRecorder()
		testApp.cancelSubscriptionAPI(w, r)
		return w
	}
	w := call("batch-test-request", 0, "")
	if w.Code != 502 {
		t.Fatalf("partial cancellation status %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		Success bool `json:"success"`
		Data    struct {
			Total, Succeeded, Failed int
			Subscriptions            []batchCancellationItem
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Success || response.Data.Total != 3 || response.Data.Succeeded != 2 || response.Data.Failed != 1 {
		t.Fatalf("partial response incorrect: %s %v", w.Body.String(), err)
	}
	// New purchases after this batch must not be swept into a retry.
	laterID := seedSubscription("batch-device@apple.com", "sub_batch_later", true)
	mu.Lock()
	failOne = false
	mu.Unlock()
	w = call("batch-test-request", 0, "")
	if w.Code != 200 {
		t.Fatalf("retry failed: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || !response.Success || response.Data.Total != 3 || response.Data.Failed != 0 {
		t.Fatalf("retry response incorrect %s", w.Body.String())
	}
	for _, id := range ids {
		var scheduled bool
		if err := a.db.QueryRow("SELECT cancel_at_period_end FROM subscriptions WHERE id=$1", id).Scan(&scheduled); err != nil || !scheduled {
			t.Fatal("batch did not cancel all selected subscriptions", err)
		}
		var queued bool
		if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM subscription_syncs WHERE subscription_id=$1 AND status='queued')", id).Scan(&queued); err != nil || !queued {
			t.Fatal("batch cancellation did not enqueue middleware notification", err)
		}
	}
	for _, id := range []int64{otherID, liveID, laterID} {
		var scheduled bool
		if err := a.db.QueryRow("SELECT cancel_at_period_end FROM subscriptions WHERE id=$1", id).Scan(&scheduled); err != nil || scheduled {
			t.Fatal("batch affected another user/mode or a later subscription", err)
		}
	}
	if w = call("batch-test-request", 0, "other-user@example.com"); w.Code != 403 {
		t.Fatalf("wrong login identity got %d", w.Code)
	}
	if w = call("single-batch-target", laterID, ""); w.Code != 200 {
		t.Fatalf("explicit single cancellation failed: %d %s", w.Code, w.Body.String())
	}
}
