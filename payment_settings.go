package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type stripeConfig struct{ Key, Webhook, Publishable string }
type paymentConfig struct {
	Mode, APIMode         string
	AllowTestEntitlements bool
	Credentials           map[string]stripeConfig
}
type stripeSettingsView struct {
	Mode, KeyMask, WebhookMask, Publishable, WebhookURL string
	Ready                                               bool
}

func settingsCipher() (cipher.AEAD, error) {
	key, err := hex.DecodeString(os.Getenv("GOPAY_SETTINGS_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("payment settings encryption key unavailable")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func sealSetting(value, label string) ([]byte, error) {
	a, err := settingsCipher()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	return a.Seal(nonce, nonce, []byte(value), []byte(label)), nil
}
func openSetting(value []byte, label string) (string, error) {
	a, err := settingsCipher()
	if err != nil {
		return "", err
	}
	if len(value) < a.NonceSize() {
		return "", errors.New("invalid encrypted setting")
	}
	result, err := a.Open(nil, value[:a.NonceSize()], value[a.NonceSize():], []byte(label))
	return string(result), err
}
func (a *app) seedPaymentSettings(ctx context.Context) error {
	mode := "live"
	if a.isSandbox() {
		mode = "test"
	}
	key, err := sealSetting(a.stripeKey, mode+":key")
	if err != nil {
		return err
	}
	webhook, err := sealSetting(a.stripeSecret, mode+":webhook")
	if err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO stripe_credentials(mode,secret_key,webhook_secret) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", mode, key, webhook); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO payment_settings(id,mode) VALUES(true,$1) ON CONFLICT DO NOTHING", mode); err != nil {
		return err
	}
	return tx.Commit()
}
func (a *app) loadPaymentConfig(ctx context.Context) (paymentConfig, error) {
	cfg := paymentConfig{Credentials: map[string]stripeConfig{}}
	rows, err := a.db.QueryContext(ctx, "SELECT s.mode,c.mode,c.secret_key,c.webhook_secret,c.publishable_key,s.allow_test_entitlements,s.api_mode FROM payment_settings s CROSS JOIN stripe_credentials c WHERE s.id=true")
	if err != nil {
		return cfg, err
	}
	defer rows.Close()
	for rows.Next() {
		var mode string
		var key, webhook []byte
		var c stripeConfig
		if err = rows.Scan(&cfg.Mode, &mode, &key, &webhook, &c.Publishable, &cfg.AllowTestEntitlements, &cfg.APIMode); err != nil {
			return cfg, err
		}
		if c.Key, err = openSetting(key, mode+":key"); err != nil {
			return cfg, err
		}
		if c.Webhook, err = openSetting(webhook, mode+":webhook"); err != nil {
			return cfg, err
		}
		cfg.Credentials[mode] = c
	}
	if err = rows.Err(); err != nil {
		return cfg, err
	}
	if cfg.Mode == "" {
		return cfg, errors.New("missing payment settings")
	}
	return cfg, nil
}

// A request gets an immutable credential snapshot. Old orders and verified
// webhook events select their original mode, independently of new checkouts.
func (a *app) withStripe(kind string, handler func(*app, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg, err := a.loadPaymentConfig(r.Context())
		if err != nil {
			http.Error(w, "支付配置暂时不可用。", 503)
			return
		}
		mode := cfg.Mode
		if kind == "checkout" && (r.URL.Query().Has("amount") || r.URL.Query().Has("currency")) {
			// Direct URLs identify their own environment. The sandbox prefix below always wins.
			mode = "live"
		}
		if kind == "api" {
			mode = cfg.APIMode
		}
		if a.prefix != "" {
			mode = "test"
		}
		if kind == "test" {
			mode = "test"
		}
		if kind == "webhook" {
			body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
			if e != nil {
				http.Error(w, "Invalid event", 400)
				return
			}
			mode = ""
			for _, m := range []string{"test", "live"} {
				if c, ok := cfg.Credentials[m]; ok && c.Webhook != "" && validStripeSignature(r.Header.Get("Stripe-Signature"), c.Webhook, body, time.Now()) {
					mode = m
					break
				}
			}
			if mode == "" || (a.prefix != "" && mode != "test") {
				http.Error(w, "Invalid Stripe signature", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		if kind == "start" || kind == "cancel" {
			if !boundedForm(w, r) {
				return
			}
		}
		key := r.URL.Query().Get("key")
		if kind == "start" {
			key = r.PostForm.Get("key")
		}
		if kind == "order" || kind == "start" {
			var test bool
			err = a.db.QueryRowContext(r.Context(), "SELECT test_mode FROM orders WHERE checkout_key=$1 AND NOT legacy", key).Scan(&test)
			if err == nil {
				mode = "live"
				if test {
					mode = "test"
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "Order unavailable", 503)
				return
			}
		}
		if kind == "cancel" {
			var test bool
			if err = a.db.QueryRowContext(r.Context(), "SELECT o.test_mode FROM subscriptions s JOIN orders o ON o.id=s.initial_order_id WHERE s.id::text=$1", r.PostForm.Get("id")).Scan(&test); err != nil {
				http.Error(w, "Subscription unavailable", 400)
				return
			}
			mode = "live"
			if test {
				mode = "test"
			}
		}
		if a.prefix != "" && mode != "test" {
			http.NotFound(w, r)
			return
		}
		snapshot := a.paymentModeSnapshot(cfg, mode)
		handler(&snapshot, w, r)
	}
}
func (a *app) paymentModeSnapshot(cfg paymentConfig, mode string) app {
	snapshot := *a
	snapshot.paymentMode = mode
	snapshot.stripeKey = cfg.Credentials[mode].Key
	snapshot.stripeSecret = cfg.Credentials[mode].Webhook
	return snapshot
}

func modeForTest(test bool) string {
	if test {
		return "test"
	}
	return "live"
}

func (a *app) snapshotForOrderMode(ctx context.Context, test bool) (app, error) {
	cfg, err := a.loadPaymentConfig(ctx)
	if err != nil {
		return app{}, err
	}
	return a.paymentModeSnapshot(cfg, modeForTest(test)), nil
}

func maskSetting(value string) string {
	if len(value) < 12 {
		return "未配置"
	}
	return "已配置 · …" + value[len(value)-4:]
}
func (a *app) paymentSettingsPage(w http.ResponseWriter, r *http.Request) {
	cfg, err := a.loadPaymentConfig(r.Context())
	if err != nil {
		http.Error(w, "无法读取支付配置。", 503)
		return
	}
	views := []stripeSettingsView{}
	for _, mode := range []string{"test", "live"} {
		c := cfg.Credentials[mode]
		views = append(views, stripeSettingsView{mode, maskSetting(c.Key), maskSetting(c.Webhook), c.Publishable, a.base + "/stripe/webhook", validStripeConfig(mode, c)})
	}
	a.page(w, "admin", map[string]any{"View": "payments", "PaymentMode": cfg.Mode, "AllowTestEntitlements": cfg.AllowTestEntitlements, "StripeSettings": views, "APIPaymentMode": cfg.APIMode, "DukPaySettings": a.dukPaySettingsViews(r.Context()), "Saved": r.URL.Query().Get("saved") == "1"})
}
func validStripeConfig(mode string, c stripeConfig) bool {
	return (mode == "test" || mode == "live") && strings.HasPrefix(c.Key, "sk_"+mode+"_") && len(c.Key) >= 20 && len(c.Key) <= 512 && strings.HasPrefix(c.Webhook, "whsec_") && len(c.Webhook) >= 12 && len(c.Webhook) <= 512 && (c.Publishable == "" || strings.HasPrefix(c.Publishable, "pk_"+mode+"_") && len(c.Publishable) <= 512) && !strings.ContainsAny(c.Key+c.Webhook+c.Publishable, "\r\n\t ")
}
func (a *app) savePaymentSettings(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	if r.PostForm.Get("action") == "test_entitlements" {
		value := r.PostForm.Get("allow_test_entitlements")
		if value != "0" && value != "1" {
			http.Error(w, "请选择是否允许沙盒测试权益。", 400)
			return
		}
		tx, err := a.db.BeginTx(r.Context(), nil)
		if err != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
		defer tx.Rollback()
		_, err = tx.ExecContext(r.Context(), "UPDATE payment_settings SET allow_test_entitlements=$1 WHERE id=true", value == "1")
		if err == nil {
			_, err = tx.ExecContext(r.Context(), "INSERT INTO audit(action,detail) VALUES('update sandbox entitlement policy',$1)", "allow_test_entitlements="+value)
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
		http.Redirect(w, r, a.prefix+"/admin/?view=payments&saved=1", 303)
		return
	}
	cfg, err := a.loadPaymentConfig(r.Context())
	if err != nil {
		http.Error(w, "无法读取支付配置。", 503)
		return
	}
	mode := r.PostForm.Get("mode")
	if r.PostForm.Get("action") == "switch" {
		if mode == "live" && os.Getenv("GOPAY_LIVE") != "1" {
			http.Error(w, "当前服务未启用正式收款。", 400)
			return
		}
		if !validStripeConfig(mode, cfg.Credentials[mode]) {
			http.Error(w, "请先保存该环境的有效密钥和 Webhook 签名密钥。", 400)
			return
		}
		tx, e := a.db.BeginTx(r.Context(), nil)
		if e != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
		defer tx.Rollback()
		_, e = tx.ExecContext(r.Context(), "UPDATE payment_settings SET mode=$1,api_mode=$1 WHERE id=true", mode)
		if e == nil {
			_, e = tx.ExecContext(r.Context(), "INSERT INTO audit(action,detail) VALUES('switch payment mode',$1)", mode)
		}
		if e == nil {
			e = tx.Commit()
		}
		if e != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
	} else {
		if mode != "test" && mode != "live" {
			http.Error(w, "Invalid mode", 400)
			return
		}
		old := cfg.Credentials[mode]
		c := old
		if v := strings.TrimSpace(r.PostForm.Get("secret_key")); v != "" {
			c.Key = v
		}
		if v := strings.TrimSpace(r.PostForm.Get("webhook_secret")); v != "" {
			c.Webhook = v
		}
		c.Publishable = strings.TrimSpace(r.PostForm.Get("publishable_key"))
		if !validStripeConfig(mode, c) {
			http.Error(w, "密钥格式不正确或与环境不匹配。", 400)
			return
		}
		if c.Key != old.Key {
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			candidate := *a
			candidate.stripeKey = c.Key
			var account struct{ ID string }
			if err = candidate.stripe(ctx, "GET", "account", nil, "", &account); err != nil || account.ID == "" {
				http.Error(w, "Stripe 无法验证该密钥，请检查密钥或网络。", 400)
				return
			}
			if old.Key != "" {
				prior := *a
				prior.stripeKey = old.Key
				var previous struct{ ID string }
				if err = prior.stripe(ctx, "GET", "account", nil, "", &previous); err != nil || previous.ID != account.ID {
					http.Error(w, "无法确认是原 Stripe 账户的密钥。为保护已有订单和订阅，请使用同一账户的密钥。", 400)
					return
				}
			}
		}
		key, e := sealSetting(c.Key, mode+":key")
		if e != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
		webhook, e := sealSetting(c.Webhook, mode+":webhook")
		if e != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
		tx, e := a.db.BeginTx(r.Context(), nil)
		if e != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
		defer tx.Rollback()
		_, e = tx.ExecContext(r.Context(), "INSERT INTO stripe_credentials(mode,secret_key,webhook_secret,publishable_key) VALUES($1,$2,$3,$4) ON CONFLICT(mode) DO UPDATE SET secret_key=EXCLUDED.secret_key,webhook_secret=EXCLUDED.webhook_secret,publishable_key=EXCLUDED.publishable_key", mode, key, webhook, c.Publishable)
		if e == nil {
			_, e = tx.ExecContext(r.Context(), "INSERT INTO audit(action,detail) VALUES('update Stripe credentials',$1)", mode+": credentials updated")
		}
		if e == nil {
			e = tx.Commit()
		}
		if e != nil {
			http.Error(w, "保存失败。", 503)
			return
		}
	}
	http.Redirect(w, r, a.prefix+"/admin/?view=payments&saved=1", 303)
}
