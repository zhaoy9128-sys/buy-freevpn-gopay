package main

import (
	"net/http/httptest"
	"testing"
)

func TestValidateSubscriptionCancelRequestRequiresBoundUserAndRequestID(t *testing.T) {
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
