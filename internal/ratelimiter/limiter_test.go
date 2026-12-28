package ratelimiter

import "testing"

func TestLimiterIndependentClients(t *testing.T) {
	limiter := NewLimiter(2, 1)

	// Client A consumes both tokens.
	if !limiter.Allow("192.168.1.10") {
		t.Fatal("client A request 1 should be allowed")
	}

	if !limiter.Allow("192.168.1.10") {
		t.Fatal("client A request 2 should be allowed")
	}

	if limiter.Allow("192.168.1.10") {
		t.Fatal("client A request 3 should be rejected")
	}

	// Client B should still have its own full bucket.
	if !limiter.Allow("192.168.1.11") {
		t.Fatal("client B should have an independent bucket")
	}
}
