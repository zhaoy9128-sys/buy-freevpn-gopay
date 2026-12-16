package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)

type dukPaySubscriptionPlan struct {
	Term   json.Number     `json:"termNo"`
	Amount json.Number     `json:"amount"`
	Status string          `json:"status"`
	End    dukPayTimeValue `json:"endTime"`
}

type dukPaySubscriptionState struct {
	AccountID      string                   `json:"accountId"`
	SubscriptionID string                   `json:"subscriptionId"`
	Status         string                   `json:"status"`
	CurrentTerm    json.Number              `json:"currentTerm"`
	Plans          []dukPaySubscriptionPlan `json:"plans"`
}

func parseDukPaySubscriptionState(raw []byte) (dukPaySubscriptionState, error) {
	var state dukPaySubscriptionState
	if err := json.Unmarshal(raw, &state); err != nil {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		present := make([]string, 0, len(fields))
		for key := range fields {
			present = append(present, key)
		}
		sort.Strings(present)
		return state, fmt.Errorf("invalid DukPay subscription query JSON (%v): %w", present, err)
	}
	if state.AccountID == "" || state.SubscriptionID == "" || strings.TrimSpace(state.Status) == "" {
		return state, fmt.Errorf("invalid DukPay subscription query response (accountId=%t subscriptionId=%t status=%t currentTerm=%t plans=%t)", state.AccountID != "", state.SubscriptionID != "", state.Status != "", state.CurrentTerm != "", state.Plans != nil)
	}
	if _, err := strconv.ParseInt(state.CurrentTerm.String(), 10, 64); err != nil {
		return state, errors.New("invalid DukPay subscription term")
	}
	return state, nil
}

func (a *app) reconcileDukPaySubscription(ctx context.Context, id int64, test bool) error {
	o, err := scanOrder(a.db.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND test_mode=$2 AND NOT legacy", id, test))
	if err != nil {
		return err
	}
	if (o.Status != "pending" && o.Status != "completed") || o.Period == "" || o.Method != "dukpay" || o.APIRequestedMethod != "dukpay-subscription" {
		return nil
	}
	var accountID, subscriptionID string
	if err = a.db.QueryRowContext(ctx, `SELECT coalesce(account_id,''),coalesce(provider_id,'') FROM dukpay_subscriptions
		WHERE order_id=$1 AND subscription_requested`, id).Scan(&accountID, &subscriptionID); err != nil {
		return err
	}
	accountID = dukPayUnscopedID(test, accountID)
	subscriptionID = dukPayUnscopedID(test, subscriptionID)
	if accountID == "" || subscriptionID == "" {
		return errors.New("DukPay subscription setup is incomplete")
	}
	cfg, err := a.loadDukPayConfig(ctx, test, true)
	if err != nil {
		return err
	}
	raw, _, _, err := a.dukPayCall(ctx, cfg, "subscriptionQuery", map[string]string{"subscriptionId": subscriptionID})
	if err != nil {
		return err
	}
	state, err := parseDukPaySubscriptionState(raw)
	if err != nil {
		return err
	}
	if state.SubscriptionID != subscriptionID || state.AccountID != accountID {
		return errors.New("DukPay subscription query returned a different account")
	}
	currentTerm, _ := strconv.Atoi(state.CurrentTerm.String())
	sort.Slice(state.Plans, func(i, j int) bool {
		left, _ := strconv.Atoi(state.Plans[i].Term.String())
		right, _ := strconv.Atoi(state.Plans[j].Term.String())
		return left < right
	})
	firstTermFailed := false
	for _, plan := range state.Plans {
		term, termErr := strconv.Atoi(plan.Term.String())
		if termErr != nil || term < 1 {
			return errors.New("DukPay subscription query returned an invalid plan term")
		}
		status := strings.ToLower(strings.TrimSpace(plan.Status))
		if term == 1 && (status == "failed" || status == "chargeback") {
			firstTermFailed = true
		}
		if status != "success" || term > currentTerm {
			continue
		}
		charge := dukPaySubscriptionCharge{
			AccountID: accountID, SubscriptionID: subscriptionID,
			OrderNo: fmt.Sprintf("reconcile:%s:%d", subscriptionID, term),
			Amount:  plan.Amount, Currency: o.Currency, Term: json.Number(strconv.Itoa(term)),
			Status: status, PeriodEnd: plan.End,
		}
		if err := a.applyDukPaySubscriptionCharge(ctx, charge, test); err != nil {
			return err
		}
	}
	providerStatus := strings.ToLower(strings.TrimSpace(state.Status))
	if providerStatus == "" {
		providerStatus = "unknown"
	}
	terminal := providerStatus == "finished" || (providerStatus == "failed" && currentTerm == 0)
	if currentTerm == 0 && (firstTermFailed || providerStatus == "failed") {
		terminal = true
		if _, err := a.db.ExecContext(ctx, `UPDATE orders SET status='failed' WHERE id=$1 AND status='pending'`, id); err != nil {
			return err
		}
		if firstTermFailed {
			providerStatus = "failed"
		}
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE dukpay_subscriptions SET provider_status=$2,last_result=$3,next_check=now()+interval '60 seconds' WHERE order_id=$1`, id, providerStatus, fmt.Sprintf("DukPay subscription status: %s (term %d)", providerStatus, currentTerm)); err != nil {
		return err
	}
	if terminal {
		_, err = a.db.ExecContext(ctx, "UPDATE dukpay_subscriptions SET next_check=now()+interval '365 days' WHERE order_id=$1", id)
	}
	return err
}

func (a *app) runDukPaySubscriptionChecks() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		var orderID int64
		var test bool
		err := a.db.QueryRowContext(ctx, `WITH n AS (
			SELECT d.order_id,o.test_mode FROM dukpay_subscriptions d JOIN orders o ON o.id=d.order_id
			WHERE d.subscription_requested AND d.provider_id IS NOT NULL AND d.next_check<=now()
			AND d.provider_status NOT IN ('finished','failed')
			AND o.period<>'' AND o.api_requested_method='dukpay-subscription' AND NOT o.legacy
			AND o.status IN ('pending','completed') AND ($1 OR o.test_mode)
			ORDER BY d.next_check LIMIT 1 FOR UPDATE OF d SKIP LOCKED
		) UPDATE dukpay_subscriptions d SET next_check=now()+interval '60 seconds' FROM n
		WHERE d.order_id=n.order_id RETURNING d.order_id,n.test_mode`, a.prefix == "").Scan(&orderID, &test)
		if err == nil {
			if reconcileErr := a.reconcileDukPaySubscription(ctx, orderID, test); reconcileErr != nil {
				detail := reconcileErr.Error()
				if len(detail) > 200 {
					detail = detail[:200]
				}
				log.Printf("DukPay subscription order %d status query failed: %v", orderID, reconcileErr)
				_, _ = a.db.ExecContext(ctx, `UPDATE dukpay_subscriptions SET last_result=$2,next_check=now()+interval '60 seconds' WHERE order_id=$1`, orderID, detail)
			}
		}
		cancel()
		if err != nil {
			time.Sleep(time.Second)
		}
	}
}
