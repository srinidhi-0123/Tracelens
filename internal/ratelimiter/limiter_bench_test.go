package ratelimiter_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"tracelens/internal/ratelimiter"
)

// benchCapacity and benchRefillRate are finite values well below float64's
// exact integer limit (~9e15), so decrementing by 1 stays exact while
// refilling 1e12 tokens/s (1,000 tokens/ns) keeps every Allow() call succeeding
// under both sequential and parallel benchmarks.
const (
	benchCapacity   = 1e12
	benchRefillRate = 1e12
)

// Note: On Windows, very fast sequential iterations may execute within a
// single clock tick and take the elapsed <= 0 early-return path in refill(),
// so results reflect a blend of early-return and full-refill iterations.
func BenchmarkTokenBucketAllow(b *testing.B) {
	bucket, err := ratelimiter.NewTokenBucket(benchCapacity, benchRefillRate)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !bucket.Allow() {
			b.Fatal("unexpected rate-limit rejection during benchmark")
		}
	}
}

// BenchmarkLimiterAllow measures the uncontended sequential cost of map lookup,
// Limiter.mu, and TokenBucket.Allow() for a single pre-warmed client IP.
func BenchmarkLimiterAllow(b *testing.B) {
	limiter := ratelimiter.NewLimiter(benchCapacity, benchRefillRate)
	const clientIP = "192.0.2.1"

	if !limiter.Allow(clientIP) {
		b.Fatal("failed to warm up client bucket")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !limiter.Allow(clientIP) {
			b.Fatal("unexpected rate-limit rejection during benchmark")
		}
	}
}

func BenchmarkLimiterAllowSingleClientParallel(b *testing.B) {
	limiter := ratelimiter.NewLimiter(benchCapacity, benchRefillRate)
	const clientIP = "192.0.2.1"

	// Pre-create the bucket outside the timed loop to measure steady-state contention.
	if !limiter.Allow(clientIP) {
		b.Fatal("failed to warm up client bucket")
	}

	var rejected atomic.Bool

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if !limiter.Allow(clientIP) {
				rejected.Store(true)
			}
		}
	})
	if rejected.Load() {
		b.Fatal("unexpected rate-limit rejection during benchmark")
	}
}

func BenchmarkLimiterAllowManyClientsParallel(b *testing.B) {
	const clientCount = 1024
	limiter := ratelimiter.NewLimiter(benchCapacity, benchRefillRate)

	clients := make([]string, clientCount)
	for i := range clients {
		clients[i] = fmt.Sprintf("10.0.%d.%d", i/256, i%256)
		// Pre-warm each bucket outside the timed loop to avoid measuring first-time allocation.
		if !limiter.Allow(clients[i]) {
			b.Fatalf("failed to warm up bucket for %s", clients[i])
		}
	}

	var nextWorker atomic.Int64
	var rejected atomic.Bool

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		idx := int(nextWorker.Add(1)-1) * 131
		for pb.Next() {
			ip := clients[idx%clientCount]
			idx++
			if !limiter.Allow(ip) {
				rejected.Store(true)
			}
		}
	})
	if rejected.Load() {
		b.Fatal("unexpected rate-limit rejection during benchmark")
	}
}
