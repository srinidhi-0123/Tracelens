package ratelimiter

import "sync"

type Limiter struct {
	mu         sync.Mutex
	buckets    map[string]*TokenBucket
	capacity   float64
	refillRate float64
}

func NewLimiter(capacity, refillRate float64) *Limiter {
	return &Limiter{
		buckets:    make(map[string]*TokenBucket),
		capacity:   capacity,
		refillRate: refillRate,
	}
}

func (l *Limiter) Allow(clientIP string) bool {
	l.mu.Lock()
	bucket, exists := l.buckets[clientIP]

	if !exists {
		newBucket, err := NewTokenBucket(l.capacity, l.refillRate)
		if err != nil {
			l.mu.Unlock()
			return false
		}

		bucket = newBucket
		l.buckets[clientIP] = bucket
	}

	l.mu.Unlock()

	return bucket.Allow()
}
