package main

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestSandboxSubscriptionDeleteRemovesOnlyRelatedTestRecords(t *testing.T) {
	dsn := os.Getenv("GOPAY_POLICY_TEST_DB")
	if dsn == "" {
		t.Skip("dedicated policy test database not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil || !strings.HasPrefix(u.Path, "/gopay_policy_test_") {
		t.Fatal("requires disposable policy test database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, schema); err != nil {
		t.Fatal(err)
	}
	key := token()
	var orderID, renewalID, subscriptionID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,period,interval_count,status,payment_method,test_mode)
		VALUES($1,'delete-fixture','Deletion fixture',100,'rub','web','delete-fixture@example.com','month',1,'completed','dukpay',true) RETURNING id`, key).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO subscriptions(initial_order_id,status)
		VALUES($1,'canceled') RETURNING id`, orderID).Scan(&subscriptionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE orders SET subscription_id=$2 WHERE id=$1`, orderID, subscriptionID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO orders(checkout_key,product_slug,product_name,amount,currency,source,email,period,interval_count,status,payment_method,test_mode,subscription_id,renewal)
		VALUES($1,'delete-fixture','Deletion fixture renewal',100,'rub','web','delete-fixture@example.com','month',1,'completed','dukpay',true,$2,true) RETURNING id`, token(), subscriptionID).Scan(&renewalID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO subscription_syncs(subscription_id) VALUES($1)", subscriptionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO subscription_cancel_targets(request_id,subscription_id,user_id,email,device_id) VALUES($1,$2,'','delete-fixture@example.com','')", "delete-fixture-cancel", subscriptionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO dukpay_subscriptions(order_id,subscription_id) VALUES($1,$2)", orderID, subscriptionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO dukpay_subscription_charges(order_id,term_no,provider_order) VALUES($1,1,'delete-fixture-charge')", orderID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO deliveries(order_id,destination) VALUES($1,'middleware'),($2,'middleware')", orderID, renewalID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO payment_api_deliveries(order_id) VALUES($1),($2)", orderID, renewalID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO order_refunds(stripe_refund,order_id,amount,status,observed_at,updated_at,sync_status)
		VALUES('delete-fixture-refund',$1,100,'succeeded',now(),now(),'sandbox')`, orderID); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db}
	target := sandboxSubscriptionDeleteTarget{InitialOrderID: orderID, Status: "canceled", PaymentMethod: "dukpay", TestMode: true}
	if err := a.deleteSandboxSubscriptionRecords(ctx, subscriptionID, target); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		query string
		args  []any
	}{
		{"SELECT count(*) FROM subscriptions WHERE id=$1", []any{subscriptionID}},
		{"SELECT count(*) FROM orders WHERE id IN ($1,$2)", []any{orderID, renewalID}},
		{"SELECT count(*) FROM deliveries WHERE order_id IN ($1,$2)", []any{orderID, renewalID}},
		{"SELECT count(*) FROM payment_api_deliveries WHERE order_id IN ($1,$2)", []any{orderID, renewalID}},
		{"SELECT count(*) FROM order_refunds WHERE order_id=$1", []any{orderID}},
		{"SELECT count(*) FROM dukpay_subscriptions WHERE order_id=$1", []any{orderID}},
		{"SELECT count(*) FROM dukpay_subscription_charges WHERE order_id=$1", []any{orderID}},
		{"SELECT count(*) FROM subscription_cancel_targets WHERE subscription_id=$1", []any{subscriptionID}},
		{"SELECT count(*) FROM subscription_syncs WHERE subscription_id=$1", []any{subscriptionID}},
	} {
		var count int
		if err := db.QueryRowContext(ctx, check.query, check.args...).Scan(&count); err != nil || count != 0 {
			t.Fatalf("related test data remains for %q: count=%d err=%v", check.query, count, err)
		}
	}
	var prodCount int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM orders WHERE test_mode=false").Scan(&prodCount); err != nil || prodCount != 0 {
		t.Fatalf("sandbox deletion affected production orders: %d %v", prodCount, err)
	}
}
