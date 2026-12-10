package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"golang.org/x/text/language"
)

func paymentRegion(raw string) string {
	raw = strings.ToUpper(strings.TrimSpace(raw))
	if len(raw) != 2 {
		return ""
	}
	r, err := language.ParseRegion(raw)
	if err != nil || !r.IsCountry() || r.String() != raw {
		return ""
	}
	return raw
}

func publicPaymentIP(raw string) string {
	ip, err := netip.ParseAddr(raw)
	if err != nil || ip.Zone() != "" || !publicAddress(ip.Unmap()) {
		return ""
	}
	return ip.Unmap().String()
}

func paymentClientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	// Nginx overwrites this header; never trust it from a direct public peer.
	if ip != nil && ip.IsLoopback() {
		if forwarded := publicPaymentIP(r.Header.Get("X-Real-IP")); forwarded != "" {
			return forwarded
		}
	}
	return publicPaymentIP(host)
}

var paymentGeoClient = &http.Client{
	Timeout:       1500 * time.Millisecond,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type paymentGeoEntry struct {
	Region  string
	Expires time.Time
}

var paymentGeoCache = struct {
	sync.Mutex
	Entries map[string]paymentGeoEntry
	Group   singleflight.Group
}{Entries: make(map[string]paymentGeoEntry)}

// The authenticated website supplies a user's IP, or the hosted checkout
// observes it directly. An API caller's server IP is never used as the buyer IP.
func lookupPaymentRegion(ctx context.Context, ip string) string {
	if publicPaymentIP(ip) == "" {
		return ""
	}
	paymentGeoCache.Lock()
	entry, ok := paymentGeoCache.Entries[ip]
	paymentGeoCache.Unlock()
	if ok && time.Now().Before(entry.Expires) {
		return entry.Region
	}
	result, _, _ := paymentGeoCache.Group.Do(ip, func() (any, error) {
		lookupCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(lookupCtx, "GET", "https://ipwho.is/"+ip+"?fields=success,country_code", nil)
		region := ""
		if err == nil {
			if response, e := paymentGeoClient.Do(req); e == nil {
				var geo struct {
					Success bool
					Country string `json:"country_code"`
				}
				if response.StatusCode == 200 && json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&geo) == nil && geo.Success {
					region = paymentRegion(geo.Country)
				}
				response.Body.Close()
			}
		}
		ttl := time.Hour
		if region == "" {
			ttl = 5 * time.Minute
		}
		paymentGeoCache.Lock()
		if len(paymentGeoCache.Entries) >= 2048 {
			paymentGeoCache.Entries = make(map[string]paymentGeoEntry)
		}
		paymentGeoCache.Entries[ip] = paymentGeoEntry{region, time.Now().Add(ttl)}
		paymentGeoCache.Unlock()
		return region, nil
	})
	region, _ := result.(string)
	return region
}

type paymentChoice struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func resolvePaymentRegion(ctx context.Context, r *http.Request, o order) (region, ip, source string) {
	ip = paymentClientIP(r)
	if o.Method != "" {
		return o.DetectedRegion, ip, o.RegionSource
	}
	region = lookupPaymentRegion(ctx, ip)
	source = "ip"
	if region == "" && o.ClientIP != "" {
		region = lookupPaymentRegion(ctx, o.ClientIP)
		source = "website_ip"
		if ip == "" {
			ip = o.ClientIP
		}
	}
	if region == "" {
		region = o.Region
		source = "website"
	}
	if region == "" {
		source = "unknown"
	}
	return
}

func (a *app) apiPaymentMethods(o order, region string) []paymentChoice {
	if region == "RU" {
		if a.dukpayReady(o.TestMode) {
			return []paymentChoice{{"dukpay", "Russian payment methods · Dukpay", "Bank cards and local Russian payment methods."}}
		}
		return []paymentChoice{{"dukpay", "Russian payment methods · Dukpay", "Dukpay test credentials are not configured yet."}}
	}
	stripe := paymentChoice{"stripe", "Card & wallets · Stripe", "Available methods are confirmed by Stripe for your currency, location and account."}
	if region == "CN" {
		stripe.Description = "Cards and eligible Alipay / WeChat Pay options are shown by Stripe when supported."
	}
	return []paymentChoice{stripe}
}

// DukPay V2 requires an RSA merchant private key and DukPay platform public
// key in addition to SecretId. A shared SecretKey alone cannot sign/encrypt V2.
func (a *app) dukpayReady(test bool) bool {
	if a.db == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := a.loadDukPayConfig(ctx, test, true)
	return err == nil
}
