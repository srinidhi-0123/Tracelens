package ratelimiter

import (
	"sync"
	"testing"
	"time"
)

func TestTokenBucketInitialCapacity(t *testing.T) {
	bucket, err := NewTokenBucket(5, 1)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 5; i++ {
		if !bucket.Allow() {
			t.Fatalf("request %d should have been allowed", i+1)
		}
	}

	if bucket.Allow() {
		t.Fatal("6th request should have been rejected")
	}
}

func TestTokenBucketRefill(t *testing.T) {
	currentTime := time.Now()

	bucket, err := NewTokenBucket(5, 1)
	if err != nil {
		t.Fatal(err)
	}

	bucket.now = func() time.Time {
		return currentTime
	}

	// Consume all 5 tokens.
	for i := 0; i < 5; i++ {
		bucket.Allow()
	}

	if bucket.Allow() {
		t.Fatal("request should be rejected when bucket is empty")
	}

	// Advance fake time by 1 second.
	currentTime = currentTime.Add(time.Second)

	if !bucket.Allow() {
		t.Fatal("request should be allowed after 1 second of refill")
	}
}

func TestTokenBucketCapacityLimit(t *testing.T) {
	currentTime := time.Now()

	bucket, err := NewTokenBucket(5, 1)
	if err != nil {
		t.Fatal(err)
	}

	bucket.now = func() time.Time {
		return currentTime
	}

	// Consume all tokens.
	for i := 0; i < 5; i++ {
		bucket.Allow()
	}

	// Advance time by 10 seconds.
	currentTime = currentTime.Add(10 * time.Second)

	// Only 5 requests should be allowed, not 10.
	for i := 0; i < 5; i++ {
		if !bucket.Allow() {
			t.Fatalf("request %d should have been allowed", i+1)
		}
	}

	if bucket.Allow() {
		t.Fatal("bucket exceeded its maximum capacity")
	}
}

func TestTokenBucketConcurrency(t *testing.T) {
	bucket, err := NewTokenBucket(5, 1)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0

	for i := 0; i < 100; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if bucket.Allow() {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	if allowed != 5 {
		t.Fatalf("expected 5 allowed requests, got %d", allowed)
	}
}
