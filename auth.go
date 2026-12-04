package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const adminSessionCookie = "__Secure-buyvpn-admin"
const adminSessionLifetime = 12 * time.Hour

func hashToken(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func validAdminHash(hash string) bool {
	if strings.HasPrefix(hash, "$2") {
		_, err := bcrypt.Cost([]byte(hash))
		return err == nil
	}
	raw, err := hex.DecodeString(hash)
	return err == nil && len(raw) == sha256.Size
}

func (a *app) validAdminCredentials(user, password string) bool {
	matchingUser := subtle.ConstantTimeCompare([]byte(user), []byte(a.adminUser)) == 1
	if strings.HasPrefix(a.adminHash, "$2") {
		matchingPassword := bcrypt.CompareHashAndPassword([]byte(a.adminHash), []byte(password)) == nil
		return matchingUser && matchingPassword
	}
	matchingPassword := subtle.ConstantTimeCompare([]byte(hashToken(password)), []byte(a.adminHash)) == 1
	return matchingUser && matchingPassword
}

func (a *app) adminSessionHash(value string) string {
	// Preserve sessions for legacy configurations until their credentials change.
	key := a.adminHash + ":" + a.prefix
	if a.adminUser != "admin" {
		key += ":" + a.adminUser
	}
	return hashToken(key + ":" + value)
}

func (a *app) adminHome(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, a.prefix+"/admin/login", http.StatusSeeOther)
}

func (a *app) adminSession(r *http.Request) (string, error) {
	cookie, err := r.Cookie(adminSessionCookie)
	if err != nil || !keyRE.MatchString(cookie.Value) {
		return "", nil
	}
	sessionHash := a.adminSessionHash(cookie.Value)
	var active bool
	err = a.db.QueryRowContext(r.Context(),
		"SELECT EXISTS(SELECT 1 FROM admin_sessions WHERE token_hash=$1 AND expires_at>now())",
		sessionHash).Scan(&active)
	if err != nil || !active {
		return "", err
	}
	return sessionHash, nil
}

func (a *app) setAdminCookie(w http.ResponseWriter, value string, lifetime time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: adminSessionCookie, Value: value, Path: a.prefix + "/admin/",
		MaxAge: int(lifetime / time.Second), Expires: time.Now().UTC().Add(lifetime),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

func (a *app) loginPage(w http.ResponseWriter, r *http.Request) {
	refundID := loginRefundOrder(r.URL.Query().Get("refund_order"))
	support := r.URL.Query().Get("support") == "1"
	session, err := a.adminSession(r)
	if err != nil {
		http.Error(w, "后台暂时不可用，请稍后再试。", http.StatusServiceUnavailable)
		return
	}
	if session != "" {
		http.Redirect(w, r, a.afterLoginURL(refundID, support), http.StatusSeeOther)
		return
	}
	a.page(w, "login", map[string]any{"RefundOrder": refundID, "Support": support})
}

func loginRefundOrder(raw string) int64 {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return 0
	}
	return id
}

func (a *app) afterLoginURL(refundID int64, support bool) string {
	if refundID > 0 {
		return refundPageURL(a.prefix, refundID)
	}
	if support {
		return a.prefix + "/admin/?view=refunds"
	}
	return a.prefix + "/admin/"
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.base {
		http.Error(w, "请求来源无效。", http.StatusForbidden)
		return
	}
	if !boundedForm(w, r) {
		return
	}
	refundID := loginRefundOrder(r.PostForm.Get("refund_order"))
	support := r.PostForm.Get("support") == "1"
	if !a.validAdminCredentials(r.PostForm.Get("username"), r.PostForm.Get("password")) {
		a.pageStatus(w, http.StatusUnauthorized, "login", map[string]any{
			"LoginError":  "用户名或密码不正确，请重试。",
			"RefundOrder": refundID,
			"Support":     support,
		})
		return
	}

	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "后台暂时不可用，请稍后再试。", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback()
	previous, _ := r.Cookie(adminSessionCookie)
	previousHash := ""
	if previous != nil && keyRE.MatchString(previous.Value) {
		previousHash = a.adminSessionHash(previous.Value)
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM admin_sessions WHERE expires_at<=now() OR token_hash=$1", previousHash)
	value := token()
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO admin_sessions(token_hash,expires_at) VALUES($1,$2)",
			a.adminSessionHash(value), time.Now().Add(adminSessionLifetime))
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		http.Error(w, "暂时无法登录，请稍后重试。", http.StatusServiceUnavailable)
		return
	}
	a.setAdminCookie(w, value, adminSessionLifetime)
	http.Redirect(w, r, a.afterLoginURL(refundID, support), http.StatusSeeOther)
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	cookie, _ := r.Cookie(adminSessionCookie)
	if _, err := a.db.ExecContext(r.Context(), "DELETE FROM admin_sessions WHERE token_hash=$1", a.adminSessionHash(cookie.Value)); err != nil {
		http.Error(w, "暂时无法退出，请稍后重试。", http.StatusServiceUnavailable)
		return
	}
	a.setAdminCookie(w, "", -time.Second)
	http.Redirect(w, r, a.prefix+"/admin/login", http.StatusSeeOther)
}

func (a *app) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.Header.Get("Origin") != a.base {
			http.Error(w, "请求来源无效。", http.StatusForbidden)
			return
		}
		session, err := a.adminSession(r)
		if err != nil {
			http.Error(w, "后台暂时不可用，请稍后再试。", http.StatusServiceUnavailable)
			return
		}
		if session == "" {
			target := a.prefix + "/admin/login"
			if r.Method == http.MethodGet && r.URL.Path == a.prefix+"/admin/refund" {
				if id := loginRefundOrder(r.URL.Query().Get("order_id")); id > 0 {
					target += "?refund_order=" + strconv.FormatInt(id, 10)
				}
			}
			if r.Method == http.MethodGet && r.URL.Path == a.prefix+"/admin/" && r.URL.Query().Get("view") == "refunds" {
				target += "?support=1"
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}
