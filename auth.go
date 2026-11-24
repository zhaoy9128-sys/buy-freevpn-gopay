package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"time"
)

const adminSessionCookie = "__Secure-buyvpn-admin"
const adminSessionLifetime = 12 * time.Hour

func hashToken(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (a *app) validAdminCredentials(user, password string) bool {
	matchingPassword := subtle.ConstantTimeCompare([]byte(hashToken(password)), []byte(a.adminHash))
	return user == "admin" && matchingPassword == 1
}

func (a *app) adminSessionHash(value string) string {
	// Password rotation invalidates existing sessions. The prefix isolates the
	// live and sandbox sessions even when they share a database.
	return hashToken(a.adminHash + ":" + a.prefix + ":" + value)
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
	session, err := a.adminSession(r)
	if err != nil {
		http.Error(w, "后台暂时不可用，请稍后再试。", http.StatusServiceUnavailable)
		return
	}
	if session != "" {
		http.Redirect(w, r, a.prefix+"/admin/", http.StatusSeeOther)
		return
	}
	a.page(w, "login", map[string]any{})
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.base {
		http.Error(w, "请求来源无效。", http.StatusForbidden)
		return
	}
	if !boundedForm(w, r) {
		return
	}
	if !a.validAdminCredentials(r.PostForm.Get("username"), r.PostForm.Get("password")) {
		a.pageStatus(w, http.StatusUnauthorized, "login", map[string]any{
			"LoginError": "用户名或密码不正确，请重试。",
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
	http.Redirect(w, r, a.prefix+"/admin/", http.StatusSeeOther)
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
			http.Redirect(w, r, a.prefix+"/admin/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}
