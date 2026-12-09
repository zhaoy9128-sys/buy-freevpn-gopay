package main

import (
	"context"
	"testing"
)

func TestPaymentReturnOriginDoesNotBlockUnconfiguredWebsite(t *testing.T) {
	ctx := context.Background()
	configured := func(_ context.Context, origin string) bool {
		return origin == "https://xxvpn.co"
	}

	if got := paymentReturnOrigin(ctx, "https://xxvpn.co/", configured); got != "https://xxvpn.co" {
		t.Fatalf("configured origin = %q, want https://xxvpn.co", got)
	}
	for _, raw := range []string{"", "https://unknown.example", "http://xxvpn.co", "https://xxvpn.co/path"} {
		if got := paymentReturnOrigin(ctx, raw, configured); got != "" {
			t.Errorf("unconfigured or invalid origin %q was retained as %q", raw, got)
		}
	}
}
