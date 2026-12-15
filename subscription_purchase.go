package main

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

var errDuplicateSubscription = errors.New("subscription already active or checkout pending")

func (o order) subscriptionBuyerKey() string {
	return strings.ToLower(o.MiddlewareBillingEmail())
}

// Serialize reservations across processes before calling Stripe.
func (a *app) reserveOrder(ctx context.Context, o order, test bool) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if o.Period != "" {
		mode := "live"
		if test {
			mode = "test"
		}
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "subscription/"+mode+"/"+strconv.FormatInt(o.ProductID, 10)+"/"+o.subscriptionBuyerKey()); err != nil {
			return err
		}
		var duplicate bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM orders o WHERE o.product_id=$1 AND o.test_mode=$2 AND NOT o.legacy
			AND o.period<>'' AND o.checkout_key<>$3
			AND lower(CASE WHEN o.source='app' AND o.device_id<>'' THEN o.device_id || '@apple.com' ELSE o.email END)=$4
			AND ((o.status='pending' AND o.created_at>now()-interval '24 hours') OR o.status='processing'
			OR (o.status='completed' AND EXISTS(SELECT 1 FROM subscriptions s
				WHERE (s.id=o.subscription_id OR s.initial_order_id=o.id)
				AND (s.status IN ('active','trialing','past_due','unpaid','paused','incomplete') OR (s.cancel_at_period_end AND s.next_payment>now())))))
		)`, o.ProductID, test, o.Key, o.subscriptionBuyerKey()).Scan(&duplicate)
		if err != nil {
			return err
		}
		if duplicate {
			return errDuplicateSubscription
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO orders(checkout_key,product_id,product_slug,product_name,image,amount,currency,source,email,user_id,device_id,origin,external_checkout_id,scheme,period,interval_count,test_mode,recurring_amount,first_discount_percent,allow_test_entitlements,catalog_product_code,api_requested_method,buyer_ip)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,($17 AND s.allow_test_entitlements),$20,$21,$22
		FROM payment_settings s WHERE s.id=true ON CONFLICT(checkout_key) DO NOTHING`, o.Key, o.ProductID, o.Slug, o.Name, o.Image, o.Amount, o.Currency, o.Source, o.Email, o.UserID, o.Device, o.Origin, o.ExternalID, o.Scheme, o.Period, o.Interval, test, o.RecurringAmount, o.FirstDiscount, o.ProductCode, o.APIRequestedMethod, o.ClientIP)
	if err != nil {
		return err
	}
	return tx.Commit()
}
