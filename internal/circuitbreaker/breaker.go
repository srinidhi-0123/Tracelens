package circuitbreaker

import (
	"fmt"
	"sync"
	"time"
)

const (
	// DefaultFailureThreshold is the number of consecutive upstream failures
	// required to transition from CLOSED to OPEN.
	DefaultFailureThreshold = 5

	// DefaultOpenTimeout is how long the circuit remains OPEN before allowing
	// a single HALF-OPEN probe request.
	DefaultOpenTimeout = 10 * time.Second
)

// State represents the current state of the circuit breaker.
type State int

const (
	StateClosed State = iota
	StateOpen
	StateHalfOpen
)

// String returns a human-readable label for the circuit breaker state.
func (s State) String() string {
	switch s {
	case StateClosed:
		return "CLOSED"
	case StateOpen:
		return "OPEN"
	case StateHalfOpen:
		return "HALF-OPEN"
	default:
		return "UNKNOWN"
	}
}

// CircuitBreaker protects an upstream service from cascading failures.
// Each allowed request receives a unique single-use token bound to the circuit
// generation at admission time, preventing both duplicate outcome reporting
// and stale outcomes from altering a newer circuit state.
// It is safe for concurrent use by multiple goroutines.
type CircuitBreaker struct {
	mu                  sync.Mutex
	state               State
	consecutiveFailures int
	failureThreshold    int
	openTimeout         time.Duration
	openedAt            time.Time
	halfOpenInFlight    bool
	generation          uint64
	nextToken           uint64
	inFlight            map[uint64]uint64
	now                 func() time.Time
}

// New creates a CircuitBreaker starting in the CLOSED state.
// failureThreshold must be at least 1 and openTimeout must be positive.
func New(failureThreshold int, openTimeout time.Duration) (*CircuitBreaker, error) {
	if failureThreshold < 1 {
		return nil, fmt.Errorf("failure threshold must be at least 1")
	}
	if openTimeout <= 0 {
		return nil, fmt.Errorf("open timeout must be positive")
	}

	return &CircuitBreaker{
		state:            StateClosed,
		failureThreshold: failureThreshold,
		openTimeout:      openTimeout,
		inFlight:         make(map[uint64]uint64),
		now:              time.Now,
	}, nil
}

// Allow reports whether a request is allowed to proceed to the upstream.
// When allowed is true, the caller may pass token to RecordSuccess or
// RecordFailure at most once after the request finishes.
func (cb *CircuitBreaker) Allow() (allowed bool, token uint64) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case StateClosed:
		return true, cb.issueTokenLocked()
	case StateOpen:
		if cb.now().Sub(cb.openedAt) < cb.openTimeout {
			return false, 0
		}
		// Atomically enter HALF-OPEN and claim the single probe slot.
		cb.state = StateHalfOpen
		cb.halfOpenInFlight = true
		cb.advanceGenerationLocked()
		return true, cb.issueTokenLocked()
	case StateHalfOpen:
		if cb.halfOpenInFlight {
			return false, 0
		}
		cb.halfOpenInFlight = true
		cb.advanceGenerationLocked()
		return true, cb.issueTokenLocked()
	default:
		return false, 0
	}
}

func (cb *CircuitBreaker) issueTokenLocked() uint64 {
	cb.nextToken++
	cb.inFlight[cb.nextToken] = cb.generation
	return cb.nextToken
}

func (cb *CircuitBreaker) advanceGenerationLocked() {
	cb.generation++
	clear(cb.inFlight)
}

func (cb *CircuitBreaker) consumeTokenLocked(token uint64) bool {
	gen, ok := cb.inFlight[token]
	if !ok {
		return false
	}
	delete(cb.inFlight, token)
	return gen == cb.generation
}

// RecordSuccess records a healthy upstream response for the given token.
// Duplicate or stale tokens are ignored.
func (cb *CircuitBreaker) RecordSuccess(token uint64) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if !cb.consumeTokenLocked(token) {
		return
	}

	switch cb.state {
	case StateClosed:
		cb.consecutiveFailures = 0
	case StateHalfOpen:
		cb.state = StateClosed
		cb.consecutiveFailures = 0
		cb.halfOpenInFlight = false
		cb.advanceGenerationLocked()
	}
}

// RecordFailure records an upstream failure for the given token.
// Duplicate or stale tokens are ignored.
func (cb *CircuitBreaker) RecordFailure(token uint64) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if !cb.consumeTokenLocked(token) {
		return
	}

	switch cb.state {
	case StateClosed:
		cb.consecutiveFailures++
		if cb.consecutiveFailures >= cb.failureThreshold {
			cb.state = StateOpen
			cb.openedAt = cb.now()
			cb.halfOpenInFlight = false
			cb.advanceGenerationLocked()
		}
	case StateHalfOpen:
		cb.state = StateOpen
		cb.openedAt = cb.now()
		cb.halfOpenInFlight = false
		cb.advanceGenerationLocked()
	}
}

// State returns the current state of the circuit breaker.
// If the OPEN timeout has elapsed, it reports StateHalfOpen without consuming
// the single HALF-OPEN probe slot.
func (cb *CircuitBreaker) State() State {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if cb.state == StateOpen && cb.now().Sub(cb.openedAt) >= cb.openTimeout {
		return StateHalfOpen
	}
	return cb.state
}
