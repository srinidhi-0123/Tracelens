package ratelimiter

import (
	"fmt"
	"math"
	"sync"
	"time"
)

type TokenBucket struct {
	capacity   float64
	tokens     float64
	refillRate float64
	lastRefill time.Time
	mu         sync.Mutex
	now        func() time.Time
}

// NewTokenBucket creates a token bucket initially filled to capacity.
// refillRate represents tokens added per second.
func NewTokenBucket(capacity, refillRate float64) (*TokenBucket, error) {
	if math.IsNaN(capacity) || math.IsInf(capacity, 0) || capacity < 1 {
		return nil, fmt.Errorf("capacity must be finite and at least 1")
	}

	if math.IsNaN(refillRate) || math.IsInf(refillRate, 0) || refillRate <= 0 {
		return nil, fmt.Errorf("refill rate must be finite and positive")
	}

	return &TokenBucket{
		capacity:   capacity,
		tokens:     capacity,
		refillRate: refillRate,
		lastRefill: time.Now(),
		now:        time.Now,
	}, nil
}

// TokenBucket implements a thread-safe token bucket rate limiter.
// It must be created using NewTokenBucket.

func (b *TokenBucket) refill() {
	now := b.now()

	elapsed := now.Sub(b.lastRefill).Seconds()
	if elapsed <= 0 {
		return
	}
	// refill updates the token count. The caller must hold b.mu.

	newTokens := elapsed * b.refillRate

	b.tokens += newTokens

	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}

	b.lastRefill = now
}

func (b *TokenBucket) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.refill()

	if b.tokens >= 1 {
		b.tokens--
		return true
	}

	return false
}
