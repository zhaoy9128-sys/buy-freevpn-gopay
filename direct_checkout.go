package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func validLinkPrice(v url.Values, expected int64, currency string) bool {
	n, err := parseAPIAmount(v.Get("amount"))
	return err == nil && n == expected && strings.EqualFold(v.Get("currency"), currency)
}

func directInputs(q url.Values, p product, source, device string) (url.Values, error) {
	for _, vs := range q {
		if len(vs) != 1 {
			return nil, fmt.Errorf("Duplicate checkout parameter")
		}
	}
	if source != q.Get("source") || (source != "web" && source != "app") {
		return nil, fmt.Errorf("Specify source=web or source=app")
	}
	if source == "web" && cleanEmail(q.Get("email")) == "" {
		return nil, fmt.Errorf("Missing or invalid buyer email")
	}
	if source == "app" && (!deviceRE.MatchString(strings.ToLower(device)) || (q.Has("device_id") && q.Has("deviceId"))) {
		return nil, fmt.Errorf("Missing or invalid device_id")
	}
	switch q.Get("payment_method") {
	case "stripe":
	case "yoomoney", "dukpay/yoomoney":
		q.Set("payment_method", "dukpay/yoomoney")
	default:
		return nil, fmt.Errorf("Specify payment_method=stripe or yoomoney")
	}
	if q.Get("subscribe") == "1" {
		scheme := q.Get("scheme_id")
		var selected *plan
		for i, pl := range p.Plans {
			if scheme == pl.Scheme && scheme != "" {
				selected = &p.Plans[i]
				break
			}
			if scheme != "" && (scheme == pl.ProductCode || scheme == strconv.Itoa(pl.Interval)+"_"+pl.Period) || scheme == "" && len(p.Plans) == 1 {
				selected = &p.Plans[i]
			}
		}
		if selected == nil {
			return nil, fmt.Errorf("Specify a valid subscription scheme_id")
		}
		q.Set("scheme_id", selected.Scheme)
		if q.Get("payment_method") == "dukpay/yoomoney" && selected.FirstDiscount > 0 && q.Get("fixed_price") != "1" {
			return nil, fmt.Errorf("YooMoney requires fixed_price=1 for equal recurring payments on this plan")
		}
	} else if q.Get("scheme_id") != "" {
		return nil, fmt.Errorf("A billing cycle requires subscribe=1")
	}
	q.Set("device_id", device)
	q.Del("key")
	q.Del("rub_quote")
	return q, nil
}

func (a *app) directCheckout(w http.ResponseWriter, r *http.Request, p product, source, device string) {
	if r.Method != http.MethodGet || strings.Contains(strings.ToLower(r.Header.Get("Sec-Purpose")+r.Header.Get("Purpose")), "prefetch") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "Invalid checkout query", 400)
		return
	}
	v, err := directInputs(q, p, source, device)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	// Reuse a short-lived, browser-specific checkout on reload without exposing
	// a receipt key in a shared product URL. Never accept a caller's order key.
	cookie, err := r.Cookie("__Host-buy-visit")
	if err != nil || !keyRE.MatchString(cookie.Value) {
		cookie = &http.Cookie{Name: "__Host-buy-visit", Value: token(), Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 900}
		http.SetCookie(w, cookie)
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("%s/%t/%d/%s", cookie.Value, a.isSandbox(), p.ID, v.Encode())))
	v.Set("key", fmt.Sprintf("%x", key[:24]))
	a.launchCheckout(w, r, p, v, true)
}
