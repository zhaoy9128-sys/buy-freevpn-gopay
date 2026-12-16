package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type sandboxSubscriptionDeleteTarget struct {
	InitialOrderID    int64
	Status            string
	PaymentMethod     string
	StripeID          string
	StripeSchedule    string
	TestMode          bool
	Legacy            bool
	OrderLegacy       bool
	CancelAtPeriodEnd bool
}

func (a *app) deleteSandboxSubscription(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "Invalid test subscription", http.StatusBadRequest)
		return
	}
	target, err := a.loadSandboxSubscriptionDeleteTarget(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Test subscription not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Unable to load test subscription", http.StatusServiceUnavailable)
		return
	}
	if !target.isSandboxRecord() {
		http.Error(w, "Only sandbox subscriptions can be deleted", http.StatusForbidden)
		return
	}
	if err = a.cancelSandboxSubscriptionProvider(r.Context(), id, target); err != nil {
		http.Error(w, "Unable to confirm sandbox renewal cancellation; record was not deleted", http.StatusBadGateway)
		return
	}
	if err = a.deleteSandboxSubscriptionRecords(r.Context(), id, target); err != nil {
		log.Printf("admin sandbox subscription deletion %d failed: %v", id, err)
		http.Error(w, "Sandbox subscription records could not be deleted", http.StatusConflict)
		return
	}
	http.Redirect(w, r, a.adminReturn(r, "subscriptions"), http.StatusSeeOther)
}

func (t sandboxSubscriptionDeleteTarget) isSandboxRecord() bool {
	return t.InitialOrderID > 0 && t.TestMode && !t.Legacy && !t.OrderLegacy
}

func (a *app) loadSandboxSubscriptionDeleteTarget(ctx context.Context, id int64) (sandboxSubscriptionDeleteTarget, error) {
	var target sandboxSubscriptionDeleteTarget
	err := a.db.QueryRowContext(ctx, `SELECT coalesce(s.initial_order_id,0),s.status,o.payment_method,
		coalesce(s.stripe_id,''),coalesce(s.stripe_schedule,''),o.test_mode,s.legacy,o.legacy,s.cancel_at_period_end
		FROM subscriptions s JOIN orders o ON o.id=s.initial_order_id WHERE s.id=$1`, id).Scan(
		&target.InitialOrderID, &target.Status, &target.PaymentMethod, &target.StripeID,
		&target.StripeSchedule, &target.TestMode, &target.Legacy, &target.OrderLegacy, &target.CancelAtPeriodEnd)
	if err != nil {
		return target, err
	}
	return target, nil
}

func (a *app) cancelSandboxSubscriptionProvider(ctx context.Context, id int64, target sandboxSubscriptionDeleteTarget) error {
	switch target.PaymentMethod {
	case "stripe":
		if target.StripeID == "" && target.StripeSchedule == "" {
			return errors.New("sandbox Stripe subscription has no provider reference")
		}
		snapshot, err := a.snapshotForOrderMode(ctx, true)
		if err != nil || !snapshot.ready() {
			return errors.New("sandbox Stripe configuration is unavailable")
		}
		if target.StripeID != "" {
			var remote stripeSubscription
			path := "subscriptions/" + url.PathEscape(target.StripeID)
			if err = snapshot.stripe(ctx, http.MethodGet, path, nil, "", &remote); err != nil {
				return err
			}
			if remote.ID != target.StripeID {
				return errors.New("Stripe returned a different subscription")
			}
			if remote.Status != "canceled" && remote.Status != "cancelled" {
				if err = snapshot.stripe(ctx, http.MethodDelete, path, nil, "", &remote); err != nil {
					return err
				}
				if remote.ID != target.StripeID || (remote.Status != "canceled" && remote.Status != "cancelled") {
					return errors.New("Stripe cancellation was not confirmed")
				}
			}
		}
		if target.StripeSchedule != "" {
			var schedule struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}
			path := "subscription_schedules/" + url.PathEscape(target.StripeSchedule)
			if err = snapshot.stripe(ctx, http.MethodGet, path, nil, "", &schedule); err != nil {
				return err
			}
			if schedule.ID != target.StripeSchedule {
				return errors.New("Stripe returned a different schedule")
			}
			if schedule.Status == "active" || schedule.Status == "not_started" {
				if err = snapshot.stripe(ctx, http.MethodPost, path+"/cancel", url.Values{"invoice_now": {"false"}, "prorate": {"false"}}, "sandbox-delete-"+strconv.FormatInt(id, 10), &schedule); err != nil {
					return err
				}
			}
			if schedule.Status != "canceled" && schedule.Status != "released" && schedule.Status != "completed" {
				return errors.New("Stripe schedule cancellation was not confirmed")
			}
		}
		return nil
	case "dukpay":
		if target.Status == "canceled" || target.Status == "cancelled" || target.CancelAtPeriodEnd {
			return nil
		}
		var providerID string
		if err := a.db.QueryRowContext(ctx, `SELECT coalesce(provider_id,'') FROM dukpay_subscriptions
			WHERE subscription_id=$1 AND order_id=$2`, id, target.InitialOrderID).Scan(&providerID); err != nil {
			return err
		}
		providerID = dukPayUnscopedID(true, providerID)
		if providerID == "" || strings.HasPrefix(providerID, "live:") {
			return errors.New("sandbox DukPay subscription has no sandbox provider reference")
		}
		cfg, err := a.loadDukPayConfig(ctx, true, false)
		if err != nil {
			return err
		}
		_, _, _, err = a.dukPayCall(ctx, cfg, "subscriptionCancel", map[string]string{"subscriptionId": providerID})
		return err
	default:
		return fmt.Errorf("unsupported sandbox subscription method %q", target.PaymentMethod)
	}
}

func (a *app) deleteSandboxSubscriptionRecords(ctx context.Context, id int64, target sandboxSubscriptionDeleteTarget) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current sandboxSubscriptionDeleteTarget
	err = tx.QueryRowContext(ctx, `SELECT coalesce(s.initial_order_id,0),s.status,o.payment_method,
		coalesce(s.stripe_id,''),coalesce(s.stripe_schedule,''),o.test_mode,s.legacy,o.legacy,s.cancel_at_period_end
		FROM subscriptions s JOIN orders o ON o.id=s.initial_order_id
		WHERE s.id=$1 AND o.id=$2 FOR UPDATE OF s,o`, id, target.InitialOrderID).Scan(
		&current.InitialOrderID, &current.Status, &current.PaymentMethod, &current.StripeID,
		&current.StripeSchedule, &current.TestMode, &current.Legacy, &current.OrderLegacy, &current.CancelAtPeriodEnd)
	if err != nil {
		return err
	}
	if !current.isSandboxRecord() || current.PaymentMethod != target.PaymentMethod {
		return errors.New("subscription is not a sandbox record")
	}
	condition := "(id=$1 OR subscription_id=$2)"
	var unsafeOrder bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM orders WHERE "+condition+" AND (NOT test_mode OR legacy))", current.InitialOrderID, id).Scan(&unsafeOrder)
	if err != nil {
		return err
	}
	if unsafeOrder {
		return errors.New("subscription has a non-sandbox or legacy order")
	}
	var sharedInitialOrder bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subscriptions other WHERE other.id<>$1
		AND other.initial_order_id IN (SELECT id FROM orders WHERE id=$2 OR subscription_id=$1))`, id, current.InitialOrderID).Scan(&sharedInitialOrder)
	if err != nil {
		return err
	}
	if sharedInitialOrder {
		return errors.New("sandbox orders are referenced by another subscription")
	}
	var orderCount int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM orders WHERE "+condition, current.InitialOrderID, id).Scan(&orderCount); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM subscription_cancel_targets WHERE subscription_id=$1", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM dukpay_subscription_charges WHERE order_id IN (
		SELECT order_id FROM dukpay_subscriptions WHERE subscription_id=$1 OR order_id IN (SELECT id FROM orders WHERE id=$2 OR subscription_id=$1))`, id, current.InitialOrderID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM dukpay_subscriptions WHERE subscription_id=$1 OR order_id IN (SELECT id FROM orders WHERE id=$2 OR subscription_id=$1)`, id, current.InitialOrderID); err != nil {
		return err
	}
	for _, table := range []string{"order_refunds", "deliveries", "payment_api_deliveries", "nspk_payments", "dukpay_payments"} {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE order_id IN (SELECT id FROM orders WHERE "+condition+")", current.InitialOrderID, id); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM subscriptions WHERE id=$1", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM orders WHERE test_mode AND NOT legacy AND "+condition, current.InitialOrderID, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit(action,detail) VALUES($1,$2)", "delete sandbox subscription", fmt.Sprintf("subscription %d; %d sandbox orders", id, orderCount)); err != nil {
		return err
	}
	return tx.Commit()
}
