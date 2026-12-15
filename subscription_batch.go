package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
)

// Persist the original selection so a retry cannot cancel subscriptions bought later.
func (a *app) resolveCancellationBatch(ctx context.Context, req subscriptionCancelRequest, test bool) ([]int64, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "cancel-batch/"+req.RequestID); err != nil {
		return nil, err
	}
	var userID, email, device string
	var mode bool
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT user_id,email,device_id,test_mode,targets FROM subscription_cancel_batches WHERE request_id=$1", req.RequestID).Scan(&userID, &email, &device, &mode, &raw)
	if err == nil {
		if userID != req.User.UserID || email != req.User.Email || device != req.User.DeviceID || mode != test {
			return nil, errCancellationRequestReused
		}
		var ids []int64
		if err = json.Unmarshal(raw, &ids); err != nil {
			return nil, err
		}
		return ids, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.id FROM subscriptions s JOIN orders initial ON initial.id=s.initial_order_id
		WHERE $1<>'' AND NOT s.legacy AND initial.test_mode=$5 AND (s.stripe_id IS NOT NULL OR (initial.payment_method='dukpay' AND initial.api_client_id IS NULL))
		AND s.status IN ('active','trialing','past_due','unpaid','paused')`+subscriptionBuyerMatch+`
		ORDER BY s.id`, req.RequestID, req.User.UserID, req.User.Email, req.User.DeviceID, test)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, sql.ErrNoRows
	}
	raw, err = json.Marshal(ids)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO subscription_cancel_batches(request_id,user_id,email,device_id,test_mode,targets)
			VALUES($1,$2,$3,$4,$5,$6)`, req.RequestID, req.User.UserID, req.User.Email, req.User.DeviceID, test, raw)
	}
	if err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}

type batchCancellationItem struct {
	SubscriptionID    int64  `json:"subscription_id"`
	Processed         bool   `json:"processed"`
	Duplicate         bool   `json:"duplicate"`
	Status            string `json:"status,omitempty"`
	CancelAtPeriodEnd bool   `json:"cancel_at_period_end"`
	EffectiveAt       string `json:"effective_at,omitempty"`
	Error             string `json:"error,omitempty"`
}

func (a *app) cancelAllSubscriptions(w http.ResponseWriter, r *http.Request, req subscriptionCancelRequest) {
	ids, err := a.resolveCancellationBatch(r.Context(), req, a.isSandbox())
	switch {
	case errors.Is(err, errCancellationRequestReused):
		http.Error(w, "Request ID already belongs to another buyer or environment", http.StatusConflict)
		return
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "Subscription not found", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "Subscription lookup failed", http.StatusServiceUnavailable)
		return
	}
	items := make([]batchCancellationItem, len(ids))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(4, len(ids)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				item := batchCancellationItem{SubscriptionID: ids[i]}
				result, err := a.cancelSubscriptionForOwner(r.Context(), ids[i], req.RequestID)
				if err != nil {
					item.Error = "Cancellation could not be confirmed; retry with the same request_id"
					log.Printf("batch cancellation subscription %d request %s: %v", ids[i], req.RequestID, err)
				} else {
					item.Processed, item.Duplicate = true, result.AlreadyRequested
					item.Status, item.CancelAtPeriodEnd, item.EffectiveAt = result.Status, result.CancelAtPeriodEnd, result.EffectiveAt
				}
				items[i] = item
			}
		}()
	}
	for i := range ids {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	succeeded, duplicate := 0, true
	for _, item := range items {
		if item.Processed {
			succeeded++
		}
		duplicate = duplicate && item.Duplicate
	}
	success := succeeded == len(items)
	data := map[string]any{"processed": success, "duplicate": duplicate, "request_id": req.RequestID,
		"scope": "all", "total": len(items), "succeeded": succeeded, "failed": len(items) - succeeded,
		"cancel_at_period_end": success, "subscriptions": items}
	if len(items) == 1 {
		data["subscription_id"], data["status"], data["effective_at"] = items[0].SubscriptionID, items[0].Status, items[0].EffectiveAt
	}
	status := http.StatusOK
	if !success {
		status = http.StatusBadGateway
	}
	respond(w, status, map[string]any{"success": success, "data": data})
}
