package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCancellationLoginBindsBuyerToAuthenticatedProfile(t *testing.T) {
	for _, tc := range []struct {
		name, email, device, userID, response string
		status                                int
		want                                  error
	}{
		{name: "email", email: "buyer@example.com", status: 200, response: `{"code":0,"data":{"id":88,"email":"Buyer@example.com"}}`},
		{name: "device account", device: "test-device", status: 200, response: `{"code":0,"data":{"id":88,"email":"test-device@apple.com"}}`},
		{name: "verified device", device: "test-device", status: 200, response: `{"code":0,"data":{"id":"88","email":"buyer@example.com","device_id":"TEST-DEVICE"}}`},
		{name: "another email", email: "other@example.com", status: 200, response: `{"code":0,"data":{"id":88,"email":"buyer@example.com"}}`, want: errCancellationIdentity},
		{name: "another device", device: "other-device", status: 200, response: `{"code":0,"data":{"id":88,"email":"test-device@apple.com"}}`, want: errCancellationIdentity},
		{name: "another user", userID: "99", status: 200, response: `{"code":0,"data":{"id":88}}`, want: errCancellationIdentity},
		{name: "expired", email: "buyer@example.com", status: 403, response: `{}`, want: errCancellationLogin},
		{name: "failed profile", email: "buyer@example.com", status: 200, response: `{"code":1,"data":{"id":88,"email":"buyer@example.com"}}`, want: errCancellationLogin},
		{name: "missing success code", email: "buyer@example.com", status: 200, response: `{"data":{"id":88,"email":"buyer@example.com"}}`, want: errCancellationLogin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v3/user/profile" || r.Method != "GET" || r.Header.Get("Authorization") != "user-login-test" {
					t.Error("unexpected profile verification request")
				}
				if r.Header.Get("X-App-Token") != "" {
					t.Error("server credential was attached to user profile verification")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.response))
			}))
			defer server.Close()
			t.Setenv("GOPAY_V3_ORIGIN", server.URL)
			a := app{hc: server.Client()}
			r := httptest.NewRequest("POST", "/", nil)
			r.Header.Set("Authorization", "user-login-test")
			var req subscriptionCancelRequest
			req.User.Email, req.User.DeviceID, req.User.UserID = tc.email, tc.device, tc.userID
			err := a.verifyCancellationLogin(r, req)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCancellationLoginDoesNotForwardCredentialsAcrossRedirect(t *testing.T) {
	redirected := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected = true }))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer server.Close()
	t.Setenv("GOPAY_V3_ORIGIN", server.URL)
	a := app{hc: server.Client()}
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("Authorization", "user-login-test")
	err := a.verifyCancellationLogin(r, subscriptionCancelRequest{})
	if err == nil || redirected {
		t.Fatalf("unexpected redirect handling: %v, redirected=%v", err, redirected)
	}
}

func TestValidateSubscriptionCancelRequestRequiresBoundUser(t *testing.T) {
	var req subscriptionCancelRequest
	req.RequestID = "cancel-request-1001"
	req.SubscriptionID = 10000003
	if validateSubscriptionCancelRequest(req) {
		t.Fatal("request without an authenticated user reference was accepted")
	}
	req.User.UserID = "12345"
	if !validateSubscriptionCancelRequest(req) {
		t.Fatal("valid user-bound cancellation request was rejected")
	}
	req.User.UserID = "0"
	if validateSubscriptionCancelRequest(req) {
		t.Fatal("zero user ID was accepted")
	}
	req.User.UserID = "12345"
	req.RequestID = "short"
	if validateSubscriptionCancelRequest(req) {
		t.Fatal("short request ID was accepted")
	}
	req.RequestID = "cancel-request-1002"
	req.SubscriptionID = 0
	if validateSubscriptionCancelRequest(req) {
		t.Fatal("identity-only cancellation requires an email or device ID")
	}
	req.User.UserID = ""
	req.User.Email = "buyer@example.com"
	if !validateSubscriptionCancelRequest(req) {
		t.Fatal("cancellation by email was rejected")
	}
	req.User.Email = ""
	req.User.DeviceID = "device-test-123"
	if !validateSubscriptionCancelRequest(req) {
		t.Fatal("cancellation by device ID was rejected")
	}
	req.RequestID = ""
	if !validateSubscriptionCancelRequest(req) {
		t.Fatal("device cancellation without request ID was rejected")
	}
	req.User.DeviceID = ""
	req.User.Email = "buyer@example.com"
	if !validateSubscriptionCancelRequest(req) {
		t.Fatal("email cancellation without request ID was rejected")
	}
}

func TestCancellationWithoutRequestIDStillVerifiesLogin(t *testing.T) {
	for _, buyer := range []string{`{"device_id":"test-device"}`, `{"email":"buyer@example.com"}`} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Setenv("GOPAY_V3_ORIGIN", server.URL)
		a := app{hc: server.Client()}
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"user":`+buyer+`}`))
		r.Header.Set("Authorization", "expired-test-login")
		w := httptest.NewRecorder()
		a.cancelSubscriptionAPI(w, r)
		server.Close()
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("request without ID returned %d, want login verification failure", w.Code)
		}
	}
}

func TestMiddlewareCredentialsMatchUsesBothV3Headers(t *testing.T) {
	t.Setenv("GOPAY_V3_APP_ID", "known-app")
	t.Setenv("GOPAY_V3_TOKEN", "known-token")
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-App-Id", "known-app")
	r.Header.Set("X-App-Token", "known-token")
	if !middlewareCredentialsMatch(r) {
		t.Fatal("valid credentials were rejected")
	}
	r.Header.Set("X-App-Token", "wrong-token")
	if middlewareCredentialsMatch(r) {
		t.Fatal("invalid token was accepted")
	}
}
