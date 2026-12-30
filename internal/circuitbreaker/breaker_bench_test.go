package circuitbreaker

import (
	"testing"
	"time"
)

func BenchmarkAllowAndRecordSuccess(b *testing.B) {
	cb, err := New(1_000_000_000, time.Second)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		allowed, token := cb.Allow()
		if !allowed {
			b.Fatal("request unexpectedly rejected")
		}
		cb.RecordSuccess(token)
	}
}

func BenchmarkAllowAndRecordFailure(b *testing.B) {
	cb, err := New(1_000_000_000, time.Second)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		allowed, token := cb.Allow()
		if !allowed {
			b.Fatal("request unexpectedly rejected")
		}
		cb.RecordFailure(token)
	}
}

func BenchmarkAllowRejectedOpen(b *testing.B) {
	cb, err := New(1, time.Second)
	if err != nil {
		b.Fatal(err)
	}

	// Freeze time so the open timeout never expires.
	fixedTime := time.Now()
	cb.now = func() time.Time {
		return fixedTime
	}

	// Trip the breaker before measuring.
	allowed, token := cb.Allow()
	if !allowed {
		b.Fatal("initial request unexpectedly rejected")
	}
	cb.RecordFailure(token)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		allowed, _ := cb.Allow()
		if allowed {
			b.Fatal("open circuit unexpectedly allowed request")
		}
	}
}

func BenchmarkHalfOpenRecoveryCycle(b *testing.B) {
	cb, err := New(1, time.Second)
	if err != nil {
		b.Fatal(err)
	}

	// Use a controllable clock so the benchmark doesn't wait in real time.
	currentTime := time.Now()
	cb.now = func() time.Time {
		return currentTime
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		// First request fails and opens the circuit.
		allowed, token := cb.Allow()
		if !allowed {
			b.Fatal("request unexpectedly rejected")
		}
		cb.RecordFailure(token)

		// Advance past the open timeout.
		currentTime = currentTime.Add(time.Second)

		// Half-open probe succeeds and closes the circuit.
		allowed, token = cb.Allow()
		if !allowed {
			b.Fatal("half-open probe unexpectedly rejected")
		}
		cb.RecordSuccess(token)
	}
}

func BenchmarkCircuitBreakerParallel(b *testing.B) {
	cb, err := New(1_000_000_000, time.Second)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			allowed, token := cb.Allow()
			if !allowed {
				b.Error("request unexpectedly rejected")
				continue
			}
			cb.RecordSuccess(token)
		}
	})
}
