package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// Stripe rounds the percentage discount to the nearest minor currency unit.
func firstPaymentAmount(amount int64, percent int) int64 {
	if percent <= 0 || percent > 99 {
		return amount
	}
	return amount - (amount*int64(percent)+50)/100
}
func renewalAmount(o order) int64 {
	if o.RecurringAmount > 0 {
		return o.RecurringAmount
	}
	return o.Amount // Orders created before introductory discounts keep their price.
}
func invoiceAmountMatches(o order, inv stripeInvoice, initial bool) bool {
	expected := renewalAmount(o)
	if initial {
		expected = o.Amount
	}
	return o.Period != "" && expected == inv.AmountPaid && o.Currency == inv.Currency
}

// Immutable, one-invoice coupons are provisioned once per environment/percent.
// The deterministic Stripe ID and idempotency key also cover concurrent requests.
func (a *app) firstPaymentCoupon(ctx context.Context, percent int) (string, error) {
	if percent < 1 || percent > 99 {
		return "", errors.New("invalid introductory discount")
	}
	var id string
	err := a.db.QueryRowContext(ctx, "SELECT coupon_id FROM discount_coupons WHERE test_mode=$1 AND percent=$2", a.isSandbox(), percent).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = "buy-first-invoice-" + strconv.Itoa(percent) + "-v1"
	var coupon struct {
		ID, Duration string
		PercentOff   float64 `json:"percent_off"`
		Valid        bool
	}
	form := url.Values{"id": {id}, "duration": {"once"}, "percent_off": {strconv.Itoa(percent)}, "name": {fmt.Sprintf("%d%% off first subscription payment", percent)}}
	err = a.stripe(ctx, "POST", "coupons", form, id, &coupon)
	if err != nil {
		err = a.stripe(ctx, "GET", "coupons/"+url.PathEscape(id), nil, "", &coupon)
	}
	if err != nil {
		return "", err
	}
	if coupon.ID != id || coupon.Duration != "once" || coupon.PercentOff != float64(percent) || !coupon.Valid {
		return "", errors.New("Stripe introductory coupon mismatch")
	}
	_, err = a.db.ExecContext(ctx, "INSERT INTO discount_coupons(test_mode,percent,coupon_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", a.isSandbox(), percent, id)
	return id, err
}
