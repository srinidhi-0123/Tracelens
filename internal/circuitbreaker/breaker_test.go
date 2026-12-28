package circuitbreaker

import (
	"sync"
	"testing"
	"time"
)

func newTestBreaker(t *testing.T, threshold int, timeout time.Duration, start time.Time) (*CircuitBreaker, *time.Time) {
	t.Helper()
	cb, err := New(threshold, timeout)
	if err != nil {
		t.Fatal(err)
	}
	current := start
	cb.now = func() time.Time { return current }
	return cb, &current
}

func TestNewValidation(t *testing.T) {
	if _, err := New(0, DefaultOpenTimeout); err == nil {
		t.Fatal("expected error for zero failure threshold")
	}
	if _, err := New(-1, DefaultOpenTimeout); err == nil {
		t.Fatal("expected error for negative failure threshold")
	}
	if _, err := New(DefaultFailureThreshold, 0); err == nil {
		t.Fatal("expected error for zero open timeout")
	}
	if _, err := New(DefaultFailureThreshold, -time.Second); err == nil {
		t.Fatal("expected error for negative open timeout")
	}
	if got := StateClosed.String(); got != "CLOSED" {
		t.Fatalf("expected CLOSED, got %q", got)
	}
	if got := StateOpen.String(); got != "OPEN" {
		t.Fatalf("expected OPEN, got %q", got)
	}
	if got := StateHalfOpen.String(); got != "HALF-OPEN" {
		t.Fatalf("expected HALF-OPEN, got %q", got)
	}
}

func TestClosedStaysClosedBelowThresholdAndResetsOnSuccess(t *testing.T) {
	cb, _ := newTestBreaker(t, DefaultFailureThreshold, DefaultOpenTimeout, time.Now())

	// 4 consecutive failures should leave the circuit CLOSED.
	for i := 0; i < 4; i++ {
		allowed, token := cb.Allow()
		if !allowed {
			t.Fatalf("request %d should be allowed while CLOSED", i+1)
		}
		cb.RecordFailure(token)
	}
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after 4 failures, got %s", cb.State())
	}

	// A single success resets the consecutive failure counter.
	allowed, token := cb.Allow()
	if !allowed {
		t.Fatal("expected request to be allowed while CLOSED")
	}
	cb.RecordSuccess(token)

	// 4 more failures should still leave the circuit CLOSED.
	for i := 0; i < 4; i++ {
		allowed, token := cb.Allow()
		if !allowed {
			t.Fatalf("post-reset request %d should be allowed", i+1)
		}
		cb.RecordFailure(token)
	}
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after reset and 4 failures, got %s", cb.State())
	}
}

func TestOpensOnConsecutiveFailuresAndRejects(t *testing.T) {
	cb, now := newTestBreaker(t, DefaultFailureThreshold, DefaultOpenTimeout, time.Now())

	for i := 0; i < DefaultFailureThreshold; i++ {
		allowed, token := cb.Allow()
		if !allowed {
			t.Fatalf("request %d should be allowed", i+1)
		}
		cb.RecordFailure(token)
	}

	if cb.State() != StateOpen {
		t.Fatalf("expected OPEN after %d failures, got %s", DefaultFailureThreshold, cb.State())
	}
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected request to be rejected immediately while OPEN")
	}

	// Just before timeout elapses, circuit must remain OPEN.
	*now = now.Add(DefaultOpenTimeout - time.Millisecond)
	if cb.State() != StateOpen {
		t.Fatalf("expected OPEN before timeout elapsed, got %s", cb.State())
	}
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected request to be rejected before timeout elapsed")
	}
}

func TestHalfOpenSingleProbeSuccessCloses(t *testing.T) {
	cb, now := newTestBreaker(t, 2, 10*time.Second, time.Now())

	// Trip the breaker.
	for i := 0; i < 2; i++ {
		_, tok := cb.Allow()
		cb.RecordFailure(tok)
	}

	// Advance past openTimeout.
	*now = now.Add(10 * time.Second)
	if cb.State() != StateHalfOpen {
		t.Fatalf("expected HALF-OPEN after timeout, got %s", cb.State())
	}

	// First request becomes the single probe.
	allowed, probeToken := cb.Allow()
	if !allowed {
		t.Fatal("expected first HALF-OPEN probe request to be allowed")
	}

	// Second concurrent request must be rejected while probe is in flight.
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected second request to be rejected while HALF-OPEN probe is in flight")
	}

	// Probe succeeds -> CLOSED.
	cb.RecordSuccess(probeToken)
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after successful probe, got %s", cb.State())
	}

	// Normal traffic resumes, and failure counter was reset.
	allowed, tok := cb.Allow()
	if !allowed {
		t.Fatal("expected traffic to resume after closing")
	}
	cb.RecordFailure(tok)
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after 1 failure post-recovery, got %s", cb.State())
	}
}

func TestHalfOpenFailedProbeReopensAndResetsTimeout(t *testing.T) {
	cb, now := newTestBreaker(t, 1, 10*time.Second, time.Now())

	_, tok := cb.Allow()
	cb.RecordFailure(tok)

	*now = now.Add(10 * time.Second)
	allowed, probeToken := cb.Allow()
	if !allowed {
		t.Fatal("expected probe request to be allowed")
	}

	// Probe fails -> back to OPEN with a fresh 10s timer.
	cb.RecordFailure(probeToken)
	if cb.State() != StateOpen {
		t.Fatalf("expected OPEN after failed probe, got %s", cb.State())
	}

	*now = now.Add(9 * time.Second)
	if allowed, _ := cb.Allow(); allowed {
		t.Fatal("expected request to be rejected before restarted timeout elapses")
	}

	*now = now.Add(1 * time.Second)
	if allowed, _ := cb.Allow(); !allowed {
		t.Fatal("expected new probe request after restarted timeout elapses")
	}
}

func TestStaleTokensIgnoredAcrossTransitions(t *testing.T) {
	cb, now := newTestBreaker(t, 2, 10*time.Second, time.Now())

	// Capture an in-flight request token while CLOSED.
	allowed, staleClosedToken := cb.Allow()
	if !allowed {
		t.Fatal("expected request to be allowed")
	}

	// Other requests fail and open the circuit.
	for i := 0; i < 2; i++ {
		_, tok := cb.Allow()
		cb.RecordFailure(tok)
	}
	if cb.State() != StateOpen {
		t.Fatalf("expected OPEN, got %s", cb.State())
	}

	// Stale CLOSED token must not close the OPEN circuit or restart openedAt.
	cb.RecordSuccess(staleClosedToken)
	cb.RecordFailure(staleClosedToken)
	if cb.State() != StateOpen {
		t.Fatalf("expected OPEN after stale token calls, got %s", cb.State())
	}

	// Enter HALF-OPEN with a new probe token.
	*now = now.Add(10 * time.Second)
	allowed, probeToken := cb.Allow()
	if !allowed {
		t.Fatal("expected HALF-OPEN probe to be allowed")
	}

	// Stale CLOSED token must not hijack the active HALF-OPEN probe.
	cb.RecordSuccess(staleClosedToken)
	cb.RecordFailure(staleClosedToken)
	if cb.State() != StateHalfOpen {
		t.Fatalf("expected HALF-OPEN to stay untouched by stale token, got %s", cb.State())
	}
	if second, _ := cb.Allow(); second {
		t.Fatal("expected probe slot to remain held")
	}

	// Real probe succeeds -> CLOSED (new generation).
	cb.RecordSuccess(probeToken)
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after valid probe success, got %s", cb.State())
	}

	// Neither the stale CLOSED token nor the already-used probe token may
	// affect the new CLOSED cycle.
	cb.RecordFailure(staleClosedToken)
	cb.RecordFailure(probeToken)
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after stale tokens in new cycle, got %s", cb.State())
	}
}

func TestHalfOpenConcurrencyAllowsSingleProbe(t *testing.T) {
	cb, now := newTestBreaker(t, 1, 10*time.Second, time.Now())

	_, tok := cb.Allow()
	cb.RecordFailure(tok)
	*now = now.Add(10 * time.Second)

	const callers = 100
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowedCount := 0
	var winningToken uint64

	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if ok, token := cb.Allow(); ok {
				mu.Lock()
				allowedCount++
				winningToken = token
				mu.Unlock()
			}
		}()
	}

	close(start)
	wg.Wait()

	if allowedCount != 1 {
		t.Fatalf("expected exactly 1 HALF-OPEN probe allowed, got %d", allowedCount)
	}

	// Completing the winning probe restores CLOSED state.
	cb.RecordSuccess(winningToken)
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after winning probe succeeded, got %s", cb.State())
	}
}

func TestCircuitBreakerConcurrentStress(t *testing.T) {
	cb, err := New(3, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if ok, tok := cb.Allow(); ok {
					if (id+i)%2 == 0 {
						cb.RecordFailure(tok)
					} else {
						cb.RecordSuccess(tok)
					}
				}
				_ = cb.State()
			}
		}(g)
	}
	wg.Wait()
}

func TestDuplicateOutcomesIgnored(t *testing.T) {
	t.Run("duplicate RecordFailure counts only once while CLOSED", func(t *testing.T) {
		cb, _ := newTestBreaker(t, DefaultFailureThreshold, DefaultOpenTimeout, time.Now())

		allowed, token := cb.Allow()
		if !allowed {
			t.Fatal("expected request to be allowed")
		}

		// Repeating RecordFailure with the same token must count as a single failure.
		for i := 0; i < 10; i++ {
			cb.RecordFailure(token)
		}
		if cb.State() != StateClosed {
			t.Fatalf("expected CLOSED after duplicate failures on one token, got %s", cb.State())
		}
		if cb.consecutiveFailures != 1 {
			t.Fatalf("expected consecutiveFailures=1, got %d", cb.consecutiveFailures)
		}

		// A later RecordSuccess with the same already-consumed token must not reset the count.
		cb.RecordSuccess(token)
		if cb.consecutiveFailures != 1 {
			t.Fatalf("expected consecutiveFailures to remain 1 after stale duplicate success, got %d", cb.consecutiveFailures)
		}

		// Zero token must also be ignored.
		cb.RecordFailure(0)
		cb.RecordSuccess(0)
		if cb.consecutiveFailures != 1 {
			t.Fatalf("expected consecutiveFailures to remain 1 after zero token, got %d", cb.consecutiveFailures)
		}

		// 4 more distinct failures should now reach threshold 5 and open the circuit.
		for i := 0; i < 4; i++ {
			ok, tok := cb.Allow()
			if !ok {
				t.Fatalf("request %d should be allowed", i+1)
			}
			cb.RecordFailure(tok)
		}
		if cb.State() != StateOpen {
			t.Fatalf("expected OPEN after 5 distinct failures, got %s", cb.State())
		}
	})

	t.Run("duplicate RecordSuccess ignores subsequent RecordFailure on same token", func(t *testing.T) {
		cb, _ := newTestBreaker(t, 2, DefaultOpenTimeout, time.Now())

		// Record 1 real failure first.
		_, tok1 := cb.Allow()
		cb.RecordFailure(tok1)

		// Second request succeeds, then erroneously reports failure multiple times.
		_, tok2 := cb.Allow()
		cb.RecordSuccess(tok2)
		cb.RecordSuccess(tok2)
		cb.RecordFailure(tok2)
		cb.RecordFailure(tok2)

		if cb.State() != StateClosed {
			t.Fatalf("expected CLOSED, got %s", cb.State())
		}
		if cb.consecutiveFailures != 0 {
			t.Fatalf("expected consecutiveFailures=0, got %d", cb.consecutiveFailures)
		}
	})

	t.Run("concurrent CLOSED requests receive distinct single-use tokens", func(t *testing.T) {
		cb, _ := newTestBreaker(t, 3, DefaultOpenTimeout, time.Now())

		ok1, tok1 := cb.Allow()
		ok2, tok2 := cb.Allow()
		if !ok1 || !ok2 {
			t.Fatal("expected concurrent CLOSED requests to be allowed")
		}
		if tok1 == tok2 {
			t.Fatalf("expected distinct tokens for concurrent CLOSED requests, both got %d", tok1)
		}

		cb.RecordFailure(tok1)
		cb.RecordFailure(tok1) // duplicate ignored
		cb.RecordFailure(tok2)
		if cb.consecutiveFailures != 2 {
			t.Fatalf("expected consecutiveFailures=2, got %d", cb.consecutiveFailures)
		}
		if cb.State() != StateClosed {
			t.Fatalf("expected CLOSED before 3rd distinct failure, got %s", cb.State())
		}
	})

	t.Run("duplicate HALF-OPEN probe outcomes cannot alter state twice", func(t *testing.T) {
		cb, now := newTestBreaker(t, 1, 10*time.Second, time.Now())

		_, tok := cb.Allow()
		cb.RecordFailure(tok)

		*now = now.Add(10 * time.Second)
		ok, probeToken := cb.Allow()
		if !ok {
			t.Fatal("expected HALF-OPEN probe to be allowed")
		}

		cb.RecordSuccess(probeToken)
		cb.RecordFailure(probeToken)
		if cb.State() != StateClosed {
			t.Fatalf("expected CLOSED after duplicate failure on consumed probe token, got %s", cb.State())
		}
		if cb.consecutiveFailures != 0 {
			t.Fatalf("expected consecutiveFailures=0, got %d", cb.consecutiveFailures)
		}
	})
}
