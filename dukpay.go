package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const dukPayTestEndpoint = "https://pre-payment.dukpay.com/public/merchant"

type dukPayConfig struct {
	SecretID, ProductID string
	Endpoint            string
	Live                bool
	MerchantPrivate     *rsa.PrivateKey
	PlatformPublic      *rsa.PublicKey
}
type dukPayEnvelope struct {
	CipherText            string `json:"cipherText"`
	EncryptedSymmetricKey string `json:"encryptedSymmetricKey"`
}
type dukPayOrderData struct {
	OrderNo      string          `json:"orderNo"`
	RefNo        string          `json:"refNo"`
	BusinessNo   string          `json:"businessNo"`
	Currency     string          `json:"currency"`
	OrderAmount  json.Number     `json:"orderAmount"`
	Status       string          `json:"status"`
	ChannelAttrs json.RawMessage `json:"channelAttrs"`
}
type dukPayCreateAttrs struct {
	CheckoutURL string `json:"checkoutUrl"`
}

func decodeDukPayPrivate(raw string) (*rsa.PrivateKey, error) {
	raw = strings.TrimSpace(raw)
	var der []byte
	if block, _ := pem.Decode([]byte(raw)); block != nil {
		der = block.Bytes
	} else {
		b, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, err
		}
		der = b
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		key, err = x509.ParsePKCS1PrivateKey(der)
	}
	if err != nil {
		return nil, err
	}
	priv, ok := key.(*rsa.PrivateKey)
	if !ok || priv.N.BitLen() != 2048 {
		return nil, errors.New("merchant key must be RSA-2048")
	}
	return priv, nil
}

func decodeDukPayPublic(raw string) (*rsa.PublicKey, error) {
	raw = strings.TrimSpace(raw)
	var der []byte
	if block, _ := pem.Decode([]byte(raw)); block != nil {
		der = block.Bytes
	} else {
		b, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, err
		}
		der = b
	}
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		key, err = x509.ParsePKCS1PublicKey(der)
	}
	if err != nil {
		return nil, err
	}
	pub, ok := key.(*rsa.PublicKey)
	if !ok || pub.N.BitLen() != 2048 {
		return nil, errors.New("platform key must be RSA-2048")
	}
	return pub, nil
}

func dukPaySettingsSource(test bool) (table, endpointSQL string) {
	if test {
		return "dukpay_test_settings", "'https://pre-payment.dukpay.com/public/merchant'::text"
	}
	return "dukpay_live_settings", "endpoint"
}

func validDukPayLiveEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.EscapedPath() != "/public/merchant" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	label, _, _ := strings.Cut(host, ".")
	return strings.HasSuffix(host, ".dukpay.com") && !strings.HasPrefix(label, "pre-") &&
		!strings.HasPrefix(label, "test") && !strings.HasPrefix(label, "sandbox") && host != "docs.dukpay.com"
}

func (a *app) loadDukPayConfig(ctx context.Context, test, requireEnabled bool) (dukPayConfig, error) {
	cfg := dukPayConfig{Live: !test}
	table, endpointSQL := dukPaySettingsSource(test)
	label := "dukpay-" + modeForTest(test) + ":"
	var sidEnc, privateEnc, publicEnc []byte
	var enabled bool
	err := a.db.QueryRowContext(ctx, "SELECT secret_id,merchant_private_key,platform_public_key,product_id,enabled,"+endpointSQL+" FROM "+table+" WHERE id=true").Scan(&sidEnc, &privateEnc, &publicEnc, &cfg.ProductID, &enabled, &cfg.Endpoint)
	if err != nil {
		return cfg, err
	}
	if requireEnabled && !enabled {
		return cfg, errors.New("DukPay channel is disabled")
	}
	if !test && !validDukPayLiveEndpoint(cfg.Endpoint) {
		return cfg, errors.New("DukPay live endpoint is missing or invalid")
	}
	if cfg.SecretID, err = openSetting(sidEnc, label+"secret-id"); err != nil {
		return cfg, err
	}
	privateRaw, err := openSetting(privateEnc, label+"merchant-private")
	if err != nil {
		return cfg, err
	}
	publicRaw, err := openSetting(publicEnc, label+"platform-public")
	if err != nil {
		return cfg, err
	}
	if len(cfg.SecretID) < 8 || len(cfg.SecretID) > 128 || strings.ContainsAny(cfg.SecretID, "\r\n ,") {
		return cfg, errors.New("invalid DukPay SecretId")
	}
	if cfg.MerchantPrivate, err = decodeDukPayPrivate(privateRaw); err != nil {
		return cfg, errors.New("invalid DukPay merchant RSA private key")
	}
	if cfg.PlatformPublic, err = decodeDukPayPublic(publicRaw); err != nil {
		return cfg, errors.New("invalid DukPay platform RSA public key")
	}
	return cfg, nil
}

type dukPaySettingsView struct {
	Mode, Endpoint, WebhookURL, ProductID, MerchantPublic string
	Enabled, Ready                                        bool
	SecretSaved, PrivateSaved, PlatformSaved              bool
}

func (a *app) dukPaySettingsViews(ctx context.Context) []dukPaySettingsView {
	views := make([]dukPaySettingsView, 0, 2)
	for _, test := range []bool{true, false} {
		mode := modeForTest(test)
		table, endpointSQL := dukPaySettingsSource(test)
		view := dukPaySettingsView{Mode: mode, WebhookURL: a.dukPayWebhookURL(test)}
		if test {
			view.Endpoint = dukPayTestEndpoint
		}
		var sid, private, public []byte
		err := a.db.QueryRowContext(ctx, "SELECT "+endpointSQL+",product_id,enabled,secret_id,merchant_private_key,platform_public_key FROM "+table+" WHERE id=true").Scan(&view.Endpoint, &view.ProductID, &view.Enabled, &sid, &private, &public)
		if err != nil {
			views = append(views, view)
			continue
		}
		label := "dukpay-" + mode + ":"
		sidValue, _ := openSetting(sid, label+"secret-id")
		privateValue, _ := openSetting(private, label+"merchant-private")
		publicValue, _ := openSetting(public, label+"platform-public")
		view.SecretSaved = sidValue != ""
		view.PrivateSaved = privateValue != ""
		view.PlatformSaved = publicValue != ""
		if err == nil && view.Enabled {
			_, err = a.loadDukPayConfig(ctx, test, true)
			view.Ready = err == nil
		}
		if !test && view.PrivateSaved {
			if key, err := decodeDukPayPrivate(privateValue); err == nil {
				if der, err := x509.MarshalPKIXPublicKey(&key.PublicKey); err == nil {
					view.MerchantPublic = base64.StdEncoding.EncodeToString(der)
				}
			}
		}
		views = append(views, view)
	}
	return views
}

func (a *app) prepareDukPayLiveMerchantKey(ctx context.Context) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO dukpay_live_settings(id) VALUES(true) ON CONFLICT DO NOTHING"); err != nil {
		return err
	}
	var saved []byte
	if err = tx.QueryRowContext(ctx, "SELECT merchant_private_key FROM dukpay_live_settings WHERE id=true FOR UPDATE").Scan(&saved); err != nil {
		return err
	}
	if len(saved) != 0 {
		raw, err := openSetting(saved, "dukpay-live:merchant-private")
		if err != nil {
			return err
		}
		if raw != "" {
			if _, err = decodeDukPayPrivate(raw); err != nil {
				return err
			}
			return tx.Commit()
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	sealed, err := sealSetting(base64.StdEncoding.EncodeToString(der), "dukpay-live:merchant-private")
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE dukpay_live_settings SET merchant_private_key=$1,updated_at=now() WHERE id=true", sealed); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit(action,detail) VALUES('prepare DukPay merchant public key','live')"); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) saveDukPaySettings(w http.ResponseWriter, r *http.Request) {
	if !boundedForm(w, r) {
		return
	}
	ctx := r.Context()
	mode := r.PostForm.Get("mode")
	if mode == "" {
		mode = "test"
	}
	if mode != "test" && mode != "live" {
		http.Error(w, "DukPay 支付环境无效", 400)
		return
	}
	test := mode == "test"
	if r.PostForm.Get("action") == "generate_merchant_key" {
		if test {
			http.Error(w, "请选择 DukPay 正式环境", 400)
			return
		}
		if err := a.prepareDukPayLiveMerchantKey(ctx); err != nil {
			http.Error(w, "无法生成正式商户公钥", 503)
			return
		}
		http.Redirect(w, r, a.prefix+"/admin/?view=payments&saved=1#dukpay-live", 303)
		return
	}
	table, endpointSQL := dukPaySettingsSource(test)
	label := "dukpay-" + mode + ":"
	var oldSID, oldPrivate, oldPublic []byte
	var oldProduct, oldEndpoint string
	err := a.db.QueryRowContext(ctx, "SELECT secret_id,merchant_private_key,platform_public_key,product_id,"+endpointSQL+" FROM "+table+" WHERE id=true").Scan(&oldSID, &oldPrivate, &oldPublic, &oldProduct, &oldEndpoint)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	} else if err != nil {
		http.Error(w, "读取 DukPay 设置失败", 503)
		return
	}
	old := func(blob []byte, label string) string {
		if len(blob) == 0 {
			return ""
		}
		v, _ := openSetting(blob, label)
		return v
	}
	sid := strings.TrimSpace(r.PostForm.Get("secret_id"))
	if sid == "" {
		sid = old(oldSID, label+"secret-id")
	}
	priv := strings.TrimSpace(r.PostForm.Get("merchant_private_key"))
	if priv == "" {
		priv = old(oldPrivate, label+"merchant-private")
	}
	pub := strings.TrimSpace(r.PostForm.Get("platform_public_key"))
	if pub == "" {
		pub = old(oldPublic, label+"platform-public")
	}
	product := strings.TrimSpace(r.PostForm.Get("product_id"))
	if product == "" {
		product = oldProduct
	}
	if len(product) > 128 || strings.ContainsAny(product, "\r\n") {
		http.Error(w, "DukPay 产品 ID 无效", 400)
		return
	}
	enabled := r.PostForm.Get("enabled") == "1"
	endpoint := strings.TrimSpace(r.PostForm.Get("endpoint"))
	if endpoint == "" {
		endpoint = oldEndpoint
	}
	if !test && endpoint != "" {
		u, parseErr := url.Parse(endpoint)
		if parseErr == nil && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" {
			u.Path = "/public/merchant"
			endpoint = u.String()
		}
	}
	if !test && (enabled || endpoint != "") && !validDukPayLiveEndpoint(endpoint) {
		http.Error(w, "请填写 DukPay 提供的正式 HTTPS API 地址，路径为 /public/merchant", 400)
		return
	}
	if enabled {
		if len(sid) < 8 || len(sid) > 128 || strings.ContainsAny(sid, "\r\n ,") {
			http.Error(w, "请填写当前环境的 DukPay SecretID", 400)
			return
		}
		if _, err = decodeDukPayPrivate(priv); err != nil {
			http.Error(w, "请填写 DukPay 商户 RSA-2048 私钥（PKCS#8 Base64 或 PEM）", 400)
			return
		}
		if _, err = decodeDukPayPublic(pub); err != nil {
			http.Error(w, "请填写 DukPay RSA-2048 平台公钥（X.509 Base64 或 PEM）", 400)
			return
		}
	}
	sidBlob, e := sealSetting(sid, label+"secret-id")
	if e != nil {
		http.Error(w, "密钥加密失败", 503)
		return
	}
	privBlob, e := sealSetting(priv, label+"merchant-private")
	if e != nil {
		http.Error(w, "密钥加密失败", 503)
		return
	}
	pubBlob, e := sealSetting(pub, label+"platform-public")
	if e != nil {
		http.Error(w, "密钥加密失败", 503)
		return
	}
	tx, e := a.db.BeginTx(ctx, nil)
	if e != nil {
		http.Error(w, "保存失败", 503)
		return
	}
	defer tx.Rollback()
	columns, values, update := "", "", ""
	args := []any{sidBlob, privBlob, pubBlob, product, enabled}
	if !test {
		columns, values, update = ",endpoint", ",$6", ",endpoint=EXCLUDED.endpoint"
		args = append(args, endpoint)
	}
	_, e = tx.ExecContext(ctx, "INSERT INTO "+table+"(id,secret_id,merchant_private_key,platform_public_key,product_id,enabled,updated_at"+columns+") VALUES(true,$1,$2,$3,$4,$5,now()"+values+") ON CONFLICT(id) DO UPDATE SET secret_id=EXCLUDED.secret_id,merchant_private_key=EXCLUDED.merchant_private_key,platform_public_key=EXCLUDED.platform_public_key,product_id=EXCLUDED.product_id,enabled=EXCLUDED.enabled,updated_at=now()"+update, args...)
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO audit(action,detail) VALUES('update DukPay settings',$1)", mode+" enabled="+strconv.FormatBool(enabled))
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		http.Error(w, "保存失败", 503)
		return
	}
	http.Redirect(w, r, a.prefix+"/admin/?view=payments&saved=1", 303)
}

func dukPayAAD(cfg dukPayConfig, reqKey, api string) []byte {
	return []byte(cfg.SecretID + "|" + reqKey + "|" + api)
}

func (a *app) dukPayEncrypt(cfg dukPayConfig, reqKey, api string, plain []byte) (dukPayEnvelope, []byte, error) {
	var env dukPayEnvelope
	key := make([]byte, 32)
	nonce := make([]byte, 12)
	if _, err := rand.Read(key); err != nil {
		return env, nil, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return env, nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return env, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return env, nil, err
	}
	sealed := gcm.Seal(nil, nonce, plain, dukPayAAD(cfg, reqKey, api))
	raw := append(nonce, sealed...)
	encKey, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, cfg.PlatformPublic, key, nil)
	if err != nil {
		return env, nil, err
	}
	env = dukPayEnvelope{CipherText: base64.StdEncoding.EncodeToString(raw), EncryptedSymmetricKey: base64.StdEncoding.EncodeToString(encKey)}
	body, err := json.Marshal(env)
	return env, body, err
}

func dukPayVerify(cfg dukPayConfig, reqKey, timestamp, api string, body []byte, signature string) bool {
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(cfg.SecretID + reqKey + timestamp + api + string(body)))
	return rsa.VerifyPKCS1v15(cfg.PlatformPublic, crypto.SHA256, h[:], sig) == nil
}

func dukPayDecrypt(cfg dukPayConfig, reqKey, api string, env dukPayEnvelope) ([]byte, error) {
	encKey, err := base64.StdEncoding.DecodeString(env.EncryptedSymmetricKey)
	if err != nil {
		return nil, err
	}
	key, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, cfg.MerchantPrivate, encKey, nil)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid DukPay AES key")
	}
	raw, err := base64.StdEncoding.DecodeString(env.CipherText)
	if err != nil || len(raw) < 12+16 {
		return nil, errors.New("invalid DukPay cipher text")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, raw[:12], raw[12:], dukPayAAD(cfg, reqKey, api))
}

func (a *app) dukPayCall(ctx context.Context, cfg dukPayConfig, api string, plain any) ([]byte, string, string, error) {
	var randomID [8]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return nil, "", "", err
	}
	requestKey := strconv.FormatUint(binary.BigEndian.Uint64(randomID[:])&0x7fffffffffffffff, 10)
	timestamp := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	data, err := json.Marshal(plain)
	if err != nil {
		return nil, "", "", err
	}
	_, body, err := a.dukPayEncrypt(cfg, requestKey, api, data)
	if err != nil {
		return nil, "", "", err
	}
	h := sha256.Sum256([]byte(cfg.SecretID + requestKey + timestamp + api + string(body)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, cfg.MerchantPrivate, crypto.SHA256, h[:])
	if err != nil {
		return nil, "", "", err
	}
	endpoint := dukPayTestEndpoint
	if cfg.Live {
		if !validDukPayLiveEndpoint(cfg.Endpoint) {
			return nil, "", "", errors.New("invalid DukPay live endpoint")
		}
		endpoint = cfg.Endpoint
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "SecretId="+cfg.SecretID+",Signature="+base64.StdEncoding.EncodeToString(sig))
	req.Header.Set("X-DUKPAY-SIGN-VERSION", "V2")
	req.Header.Set("X-DUKPAY-API", api)
	req.Header.Set("X-DUKPAY-REQ-KEY", requestKey)
	req.Header.Set("X-DUKPAY-TIMESTAMP", timestamp)
	if cfg.ProductID != "" {
		req.Header.Set("X-PRODUCT-ID", cfg.ProductID)
	}
	resp, err := a.hc.Do(req)
	if err != nil {
		return nil, requestKey, timestamp, errors.New("DukPay API network error")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, requestKey, timestamp, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, requestKey, timestamp, fmt.Errorf("DukPay API HTTP %d", resp.StatusCode)
	}
	var providerError struct {
		Code    json.Number `json:"code"`
		Message string      `json:"message"`
	}
	if json.Unmarshal(raw, &providerError) == nil && providerError.Code.String() != "" && providerError.Code.String() != "0" {
		message := strings.TrimSpace(providerError.Message)
		if len(message) > 120 {
			message = message[:120]
		}
		message = strings.ReplaceAll(message, cfg.SecretID, "[redacted]")
		return nil, requestKey, timestamp, fmt.Errorf("DukPay API rejected the request (code %s): %s", providerError.Code.String(), message)
	}
	if !dukPayVerify(cfg, requestKey, timestamp, api, raw, resp.Header.Get("X-DUKPAY-RESP-SIGN")) {
		var safe struct {
			Code    json.Number `json:"code"`
			Message string      `json:"message"`
		}
		_ = json.Unmarshal(raw, &safe)
		message := strings.TrimSpace(safe.Message)
		if len(message) > 120 {
			message = message[:120]
		}
		return nil, requestKey, timestamp, fmt.Errorf("DukPay response signature verification failed (HTTP %d, signature present=%t, response code=%s, message=%q)", resp.StatusCode, resp.Header.Get("X-DUKPAY-RESP-SIGN") != "", safe.Code.String(), message)
	}
	var result struct {
		Code json.Number     `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Code.String() != "0" {
		return nil, requestKey, timestamp, errors.New("DukPay rejected the test order")
	}
	// The cancellation response may omit data. The signature still covers
	// the complete successful response, including its result code.
	if api == "subscriptionCancel" && (len(result.Data) == 0 || string(result.Data) == "null" || string(result.Data) == `""`) {
		return nil, requestKey, timestamp, nil
	}
	var envelope dukPayEnvelope
	if json.Unmarshal(result.Data, &envelope) != nil {
		return nil, requestKey, timestamp, errors.New("invalid DukPay response envelope")
	}
	plainResp, err := dukPayDecrypt(cfg, requestKey, api, envelope)
	if err != nil {
		return nil, requestKey, timestamp, errors.New("DukPay response decryption failed")
	}
	return plainResp, requestKey, timestamp, nil
}

func dukPayCheckoutURL(raw string) bool {
	u, e := url.Parse(strings.TrimSpace(raw))
	return e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "443")
}

type dukPayChannel struct {
	Code, Slug, Name, Hint string
	MinRUB, MaxRUB         int64
}

var dukPayChannels = [...]dukPayChannel{
	{"SBER_PAY", "sberpay", "SberPay", "Через приложение СберБанк Онлайн", 1, 500000},
	{"YOOMONEY", "yoomoney", "ЮMoney", "Кошелёк ЮMoney", 1, 250000},
	{"BANK_CARD", "bank-card", "Банковская карта", "Оплата картой на странице банка", 5, 350000},
}

func checkoutDukPayChannel(method string) (dukPayChannel, bool) {
	slug, ok := strings.CutPrefix(method, "dukpay/")
	if !ok {
		return dukPayChannel{}, false
	}
	for _, channel := range dukPayChannels {
		if channel.Slug == slug {
			return channel, true
		}
	}
	return dukPayChannel{}, false
}

func (c dukPayChannel) allows(o order) bool {
	if c.Code == "YOOMONEY" && o.Currency != "rub" {
		return false
	}
	return o.Currency != "rub" || (o.Amount >= c.MinRUB*100 && o.Amount <= c.MaxRUB*100)
}

var errDukPayChannelLocked = errors.New("DukPay channel already selected")

func dukPayMobileNumber(raw string) string {
	digits := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(raw))
	digits = strings.TrimPrefix(digits, "+")
	if len(digits) == 11 && (digits[0] == '7' || digits[0] == '8') {
		digits = digits[1:]
	}
	if len(digits) != 10 || digits[0] != '9' {
		return ""
	}
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return ""
		}
	}
	return "+7" + digits
}

func dukPayProperties(channel, ip, description, userAgent, phone string) map[string]string {
	properties := map[string]string{"clientIp": ip, "device": "pc", "description": description}
	switch channel {
	case "TINKOFF_PAY":
		agent := strings.ToLower(userAgent)
		switch {
		case strings.Contains(agent, "android"):
			properties["device"], properties["os"] = "mobile", "Android"
		case strings.Contains(agent, "iphone"), strings.Contains(agent, "ipad"), strings.Contains(agent, "ipod"):
			properties["device"], properties["os"] = "mobile", "iOS"
		default:
			properties["os"] = "Windows"
		}
	case "DCB":
		properties["phone"] = phone
	}
	return properties
}

func dukPayScopedID(test bool, id string) string {
	if !test && id != "" {
		return "live:" + id
	}
	return id
}

func dukPayUnscopedID(test bool, id string) string {
	if !test {
		return strings.TrimPrefix(id, "live:")
	}
	return id
}

func (a *app) dukPayWebhookURL(test bool) string {
	path := "/dukpay/webhook"
	if !test {
		path += "/live"
	}
	return a.base + a.prefix + path
}

// DukPay can serialize amounts with trailing fractional zeros (e.g. 100.000000).
// Keep the exact minor-unit comparison and reject any nonzero sub-cent amount.
func parseDukPayAmount(raw string) (int64, error) {
	whole, fraction, hasFraction := strings.Cut(raw, ".")
	if hasFraction && len(fraction) > 2 {
		if strings.Trim(fraction[2:], "0") != "" {
			return 0, errors.New("DukPay amount has nonzero sub-cent precision")
		}
		raw = whole + "." + fraction[:2]
	}
	return parseAPIAmount(raw)
}

func (a *app) openDukPay(ctx context.Context, o order, channel string, properties map[string]string, cfg dukPayConfig) (string, error) {
	if o.TestMode == cfg.Live || (o.APIClient == "" && o.Source != "web" && o.Source != "app") || (o.Currency != "usd" && o.Currency != "rub") {
		return "", errors.New("DukPay requires an eligible order for this environment")
	}
	businessNo := "GP" + strconv.FormatInt(o.ID, 10)
	res, err := a.db.ExecContext(ctx, "INSERT INTO dukpay_payments(order_id,business_no,status,channel,next_check) VALUES($1,$2,'creating',$3,now()+interval '30 seconds') ON CONFLICT(order_id) DO NOTHING", o.ID, businessNo, channel)
	if err != nil {
		return "", err
	}
	inserted, _ := res.RowsAffected()
	var savedChannel, payURL string
	if err = a.db.QueryRowContext(ctx, "SELECT channel,payment_url FROM dukpay_payments WHERE order_id=$1", o.ID).Scan(&savedChannel, &payURL); err != nil {
		return "", err
	}
	if savedChannel != channel {
		return "", errDukPayChannelLocked
	}
	if dukPayCheckoutURL(payURL) {
		return payURL, nil
	}
	if inserted == 0 {
		if err = a.confirmDukPay(ctx, businessNo, o.TestMode); err == nil {
			if a.db.QueryRowContext(ctx, "SELECT payment_url FROM dukpay_payments WHERE order_id=$1", o.ID).Scan(&payURL) == nil && dukPayCheckoutURL(payURL) {
				return payURL, nil
			}
		}
		return "", errors.New("DukPay order creation outcome unknown; refusing duplicate")
	}
	defer func() {
		a.db.ExecContext(context.Background(), "UPDATE dukpay_payments SET status='unknown',next_check=now()+interval '15 seconds' WHERE order_id=$1 AND status='creating'", o.ID)
	}()
	plain := map[string]any{"businessNo": businessNo, "country": "RUS", "paymentMethod": channel, "currency": strings.ToUpper(o.Currency), "orderAmount": apiMoney(o.Amount), "callbackUrl": a.dukPayWebhookURL(o.TestMode), "redirectUrl": a.base + a.prefix + "/dukpay/return?key=" + url.QueryEscape(o.Key), "properties": properties}
	response, requestKey, _, err := a.dukPayCall(ctx, cfg, "orderCreateV2", plain)
	if err != nil {
		if requestKey != "" {
			err = fmt.Errorf("orderCreateV2 request_key=%s: %w", requestKey, err)
		}
		a.db.ExecContext(ctx, "UPDATE dukpay_payments SET status='unknown',last_result=$2,next_check=now()+interval '15 seconds',updated_at=now() WHERE order_id=$1 AND status='creating'", o.ID, err.Error())
		return "", err
	}
	var result dukPayOrderData
	if err = json.Unmarshal(response, &result); err != nil {
		return "", errors.New("invalid DukPay order response")
	}
	var attrs dukPayCreateAttrs
	amount, amountErr := parseDukPayAmount(result.OrderAmount.String())
	if json.Unmarshal(result.ChannelAttrs, &attrs) != nil || result.OrderNo == "" || (result.BusinessNo != "" && result.BusinessNo != businessNo) || amountErr != nil || amount != o.Amount || strings.ToLower(result.Currency) != o.Currency || result.Status != "init" || !dukPayCheckoutURL(attrs.CheckoutURL) {
		return "", errors.New("DukPay order response did not match the request")
	}
	_, err = a.db.ExecContext(ctx, "UPDATE dukpay_payments SET order_no=$2,payment_url=$3,status=CASE WHEN status IN ('success','failed') THEN status ELSE 'init' END,last_result='DukPay order initialized',next_check=now()+interval '30 seconds',updated_at=now() WHERE order_id=$1 AND (order_no IS NULL OR order_no=$2)", o.ID, dukPayScopedID(o.TestMode, result.OrderNo), attrs.CheckoutURL)
	if err != nil {
		return "", err
	}
	return attrs.CheckoutURL, nil
}

func (a *app) dukPayQuery(ctx context.Context, cfg dukPayConfig, businessNo string) (dukPayOrderData, error) {
	plain, _, _, err := a.dukPayCall(ctx, cfg, "orderQueryV2", map[string]string{"businessNo": businessNo})
	if err != nil {
		return dukPayOrderData{}, err
	}
	var raw json.RawMessage
	if err = json.Unmarshal(plain, &raw); err != nil {
		return dukPayOrderData{}, err
	}
	var one dukPayOrderData
	if json.Unmarshal(raw, &one) == nil && one.BusinessNo != "" {
		return one, nil
	}
	var list []dukPayOrderData
	if json.Unmarshal(raw, &list) != nil {
		return one, errors.New("invalid DukPay order query response")
	}
	for _, item := range list {
		if item.BusinessNo == businessNo {
			return item, nil
		}
	}
	return one, sql.ErrNoRows
}

func (a *app) applyDukPayStatus(ctx context.Context, data dukPayOrderData, test bool) error {
	if data.BusinessNo == "" || data.OrderNo == "" || (data.Status != "success" && data.Status != "failed" && data.Status != "init") {
		return errors.New("invalid DukPay status")
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	var savedOrder sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT order_id,order_no FROM dukpay_payments WHERE business_no=$1 FOR UPDATE", data.BusinessNo).Scan(&id, &savedOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("DukPay business order not found")
	}
	if err != nil {
		return err
	}
	o, err := scanOrder(tx.QueryRowContext(ctx, "SELECT "+orderFields+" FROM orders WHERE id=$1 AND test_mode=$2 FOR UPDATE", id, test))
	if err != nil {
		return err
	}
	amount, e := parseDukPayAmount(data.OrderAmount.String())
	if e != nil || o.Method != "dukpay" || amount != o.Amount || strings.ToLower(data.Currency) != o.Currency || (savedOrder.String != "" && savedOrder.String != dukPayScopedID(test, data.OrderNo)) {
		return errors.New("DukPay payment does not match the saved order")
	}
	if savedOrder.String == "" {
		if _, err = tx.ExecContext(ctx, "UPDATE dukpay_payments SET order_no=$2 WHERE order_id=$1", id, dukPayScopedID(test, data.OrderNo)); err != nil {
			return err
		}
	}
	if o.Status == "completed" {
		return tx.Commit()
	}
	var attrs dukPayCreateAttrs
	if json.Unmarshal(data.ChannelAttrs, &attrs) == nil && dukPayCheckoutURL(attrs.CheckoutURL) {
		if _, err = tx.ExecContext(ctx, "UPDATE dukpay_payments SET payment_url=$2 WHERE order_id=$1", id, attrs.CheckoutURL); err != nil {
			return err
		}
	}
	if data.Status == "success" {
		if o.Status != "completed" {
			if _, err = tx.ExecContext(ctx, "UPDATE orders SET status='completed',payment_method='dukpay',gateway_reference=$2,paid_at=now() WHERE id=$1", id, "dukpay_"+data.OrderNo); err != nil {
				return err
			}
			if err = enqueueDeliveries(ctx, tx, o); err != nil {
				return err
			}
		}
	} else if data.Status == "failed" && o.Status == "pending" {
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET status='failed',payment_method='dukpay' WHERE id=$1", id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE dukpay_payments SET status=$2,last_result=$3,updated_at=now(),next_check=now()+interval '30 seconds' WHERE order_id=$1", id, data.Status, "DukPay status: "+data.Status)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) confirmDukPay(ctx context.Context, businessNo string, test bool) error {
	cfg, err := a.loadDukPayConfig(ctx, test, false)
	if err != nil {
		return err
	}
	data, err := a.dukPayQuery(ctx, cfg, businessNo)
	if err != nil {
		return err
	}
	return a.applyDukPayStatus(ctx, data, test)
}

func (a *app) dukpayWebhook(w http.ResponseWriter, r *http.Request) {
	a.dukpayWebhookMode(w, r, true)
}

func (a *app) dukpayWebhookMode(w http.ResponseWriter, r *http.Request, test bool) {
	cfg, err := a.loadDukPayConfig(r.Context(), test, false)
	if err != nil {
		http.Error(w, "DukPay callback unavailable", 503)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil {
		http.Error(w, "Invalid callback", 400)
		return
	}
	reqKey, timestamp, api := r.Header.Get("X-DUKPAY-REQ-KEY"), r.Header.Get("X-DUKPAY-TIMESTAMP"), r.Header.Get("X-DUKPAY-API")
	kind := r.Header.Get("callback-type")
	if reqKey == "" || api != "dukpay-callback" || (kind != "payment_order" && kind != "subscription_order") || !dukPayVerify(cfg, reqKey, timestamp, api, body, r.Header.Get("X-DUKPAY-RESP-SIGN")) {
		http.Error(w, "Invalid DukPay signature", 400)
		return
	}
	var env dukPayEnvelope
	if json.Unmarshal(body, &env) != nil {
		http.Error(w, "Invalid callback envelope", 400)
		return
	}
	plain, err := dukPayDecrypt(cfg, reqKey, api, env)
	if err != nil {
		http.Error(w, "Invalid callback payload", 400)
		return
	}
	if kind == "subscription_order" {
		var charge dukPaySubscriptionCharge
		if json.Unmarshal(plain, &charge) != nil {
			http.Error(w, "Invalid callback fields", 400)
			return
		}
		if err := a.applyDukPaySubscriptionCharge(r.Context(), charge, test); err != nil {
			http.Error(w, "Callback not processed", 503)
			return
		}
		respond(w, 200, map[string]int{"code": 0})
		return
	}
	var data dukPayOrderData
	if json.Unmarshal(plain, &data) != nil {
		http.Error(w, "Invalid callback fields", 400)
		return
	}
	if err = a.applyDukPayStatus(r.Context(), data, test); err != nil {
		http.Error(w, "Callback not processed", 503)
		return
	}
	respond(w, 200, map[string]int{"code": 0})
}

func (a *app) dukpayReturn(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if !keyRE.MatchString(key) {
		http.NotFound(w, r)
		return
	}
	var business string
	if err := a.db.QueryRowContext(r.Context(), "SELECT d.business_no FROM dukpay_payments d JOIN orders o ON o.id=d.order_id WHERE o.checkout_key=$1 AND o.test_mode=$2", key, a.isSandbox()).Scan(&business); err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		_ = a.confirmDukPay(ctx, business, a.isSandbox())
		cancel()
	}
	http.Redirect(w, r, a.receiptURL(key), http.StatusSeeOther)
}

func (a *app) runDukPayChecks() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		var business string
		var test bool
		err := a.db.QueryRowContext(ctx, `WITH n AS (SELECT d.order_id,o.test_mode FROM dukpay_payments d JOIN orders o ON o.id=d.order_id WHERE d.status IN ('creating','init','unknown') AND d.next_check<=now() AND o.status='pending' AND ($1 OR o.test_mode) ORDER BY d.next_check LIMIT 1 FOR UPDATE OF d SKIP LOCKED) UPDATE dukpay_payments d SET next_check=now()+interval '30 seconds' FROM n WHERE d.order_id=n.order_id RETURNING d.business_no,n.test_mode`, a.prefix == "").Scan(&business, &test)
		if err == nil {
			if e := a.confirmDukPay(ctx, business, test); e != nil {
				a.db.ExecContext(ctx, "UPDATE dukpay_payments SET last_result=CASE WHEN status='init' OR last_result='' THEN $2 ELSE last_result END,next_check=now()+interval '60 seconds' WHERE business_no=$1", business, "DukPay status could not be confirmed")
			}
		}
		cancel()
		if err != nil {
			time.Sleep(time.Second)
		}
	}
}
