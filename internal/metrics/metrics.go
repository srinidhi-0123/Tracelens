package metrics

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// Metrics tracks total requests, per-status-code counts, and a bounded rolling
// window of recent request latencies using a fixed-size circular buffer.
// It is safe for concurrent use by multiple goroutines.
type Metrics struct {
	mu            sync.RWMutex
	windowSize    int
	maxEndpoints  int
	totalRequests int64
	statusCounts  map[int]int64
	latencies     []time.Duration
	nextIndex     int
	count         int
	endpoints     map[string]*Metrics
}

// Snapshot is an immutable, point-in-time view of the collected metrics.
type Snapshot struct {
	TotalRequests int64
	StatusCounts  map[int]int64
	SampleCount   int
	P50           time.Duration
	P95           time.Duration
	P99           time.Duration
}

// NewMetrics creates a Metrics instance that retains up to windowSize of the
// most recent latency samples. windowSize must be greater than 0.
func NewMetrics(windowSize int) (*Metrics, error) {
	if windowSize <= 0 {
		return nil, fmt.Errorf("window size must be greater than 0")
	}

	return &Metrics{
		windowSize:   windowSize,
		maxEndpoints: DefaultMaxEndpoints,
		statusCounts: make(map[int]int64),
		latencies:    make([]time.Duration, windowSize),
	}, nil
}

// Record adds a single request's status code and latency to the metrics.
// Negative latencies are clamped to 0.
func (m *Metrics) Record(statusCode int, latency time.Duration) {
	if latency < 0 {
		latency = 0
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.totalRequests++
	m.statusCounts[statusCode]++

	m.latencies[m.nextIndex] = latency
	m.nextIndex = (m.nextIndex + 1) % len(m.latencies)
	if m.count < len(m.latencies) {
		m.count++
	}
}

// Snapshot returns a point-in-time copy of counts and latency percentiles.
// Samples are copied out in chronological order while holding a read lock, and
// sorting happens only after the lock is released.
func (m *Metrics) Snapshot() Snapshot {
	m.mu.RLock()
	totalRequests := m.totalRequests

	statusCounts := make(map[int]int64, len(m.statusCounts))
	for code, count := range m.statusCounts {
		statusCounts[code] = count
	}

	samples := m.copySamplesLocked()
	m.mu.RUnlock()

	// Sort outside the lock so Record calls are never blocked by sorting.
	slices.Sort(samples)

	return Snapshot{
		TotalRequests: totalRequests,
		StatusCounts:  statusCounts,
		SampleCount:   len(samples),
		P50:           percentile(samples, 50),
		P95:           percentile(samples, 95),
		P99:           percentile(samples, 99),
	}
}

// copySamplesLocked returns a new slice containing all valid latency samples
// in chronological order (oldest to newest). Caller must hold m.mu.
func (m *Metrics) copySamplesLocked() []time.Duration {
	if m.count == 0 {
		return nil
	}

	samples := make([]time.Duration, m.count)
	if m.count < len(m.latencies) {
		// Buffer has not wrapped yet; valid samples start at index 0.
		copy(samples, m.latencies[:m.count])
		return samples
	}

	// Buffer is full; nextIndex points to the oldest sample.
	n := copy(samples, m.latencies[m.nextIndex:])
	copy(samples[n:], m.latencies[:m.nextIndex])
	return samples
}

// percentile computes the nearest-rank percentile for an ascending-sorted slice.
// p is expected to be an integer percentile such as 50, 95, or 99.
func percentile(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}

	// Integer ceiling of (p * len(sorted)) / 100 avoids floating-point rounding quirks.
	rank := (p*len(sorted) + 99) / 100
	index := rank - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}

	return sorted[index]
}
