package main

import (
	"bytes"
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
	"os"
	"time"
)

const leaseDeviceRegistration = `
	WITH next AS (
		SELECT device_id FROM device_accounts
		WHERE status IN ('queued','sending') AND next_at<=now()
		ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED
	)
	UPDATE device_accounts a SET status='sending',attempts=a.attempts+1,
		next_at=now()+interval '45 seconds'
	FROM next WHERE a.device_id=next.device_id
	RETURNING a.device_id,a.attempts`

const saveDeviceRegistration = `
	UPDATE device_accounts SET status=$3,last_result=$4,
		next_at=now()+make_interval(secs => $5)
	WHERE device_id=$1 AND attempts=$2`

func (a *app) runRegistrations() {
	if a.isSandbox() {
		return
	}
	for {
		if !a.registerNext() {
			time.Sleep(time.Second)
		}
	}
}

func (a *app) registerNext() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var device string
	var attempt int
	err := a.db.QueryRowContext(ctx, leaseDeviceRegistration).Scan(&device, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		log.Print("device registration storage: ", err)
		return false
	}

	status, result := "registered", "confirmed"
	if err = a.registerDevice(ctx, device); err != nil {
		status, result = "queued", err.Error()
		if attempt >= 8 {
			status = "failed"
		}
	}
	saveCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	delay := 5 * (1 << min(attempt, 9))
	_, err = a.db.ExecContext(saveCtx, saveDeviceRegistration, device, attempt, status, result, float64(delay))
	if err != nil {
		log.Print("record device registration: ", err)
	}
	return true
}

func (a *app) registerDevice(ctx context.Context, device string) error {
	base := normalOrigin(os.Getenv("GOPAY_V3_ORIGIN"))
	secret := os.Getenv("GOPAY_DEVICE_SECRET")
	if base == "" || !deviceRE.MatchString(device) || len(secret) < 32 {
		return errors.New("device registration is not configured")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("device-account:" + device))
	password := hex.EncodeToString(mac.Sum(nil))
	body, err := json.Marshal(map[string]string{"email": device + "@apple.com", "password": password})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/api/v1/passport/auth/register", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return errors.New("device registration network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("device registration HTTP %d", resp.StatusCode)
	}
	var ack struct {
		Status string
		Code   json.RawMessage
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ack); err != nil {
		return errors.New("invalid device registration response")
	}
	if ack.Status != "success" && string(ack.Code) != "0" && string(ack.Code) != `"0"` {
		return errors.New("middleware did not confirm device registration")
	}
	return nil
}
