package metrics

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestNewMetricsValidation(t *testing.T) {
	for _, size := range []int{0, -1, -100} {
		if _, err := NewMetrics(size); err == nil {
			t.Fatalf("expected error for windowSize %d, got nil", size)
		}
	}

	m, err := NewMetrics(10)
	if err != nil {
		t.Fatalf("unexpected error for valid windowSize: %v", err)
	}
	if m == nil {
		t.Fatal("expected non-nil Metrics instance")
	}
}

func TestMetricsEmptySnapshot(t *testing.T) {
	m, err := NewMetrics(10)
	if err != nil {
		t.Fatal(err)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 0 {
		t.Fatalf("expected 0 total requests, got %d", snap.TotalRequests)
	}
	if len(snap.StatusCounts) != 0 {
		t.Fatalf("expected empty status counts, got %v", snap.StatusCounts)
	}
	if snap.SampleCount != 0 {
		t.Fatalf("expected 0 samples, got %d", snap.SampleCount)
	}
	if snap.P50 != 0 || snap.P95 != 0 || snap.P99 != 0 {
		t.Fatalf("expected zero percentiles, got p50=%v p95=%v p99=%v", snap.P50, snap.P95, snap.P99)
	}
}

func TestMetricsCountsAndStatusCodes(t *testing.T) {
	m, err := NewMetrics(10)
	if err != nil {
		t.Fatal(err)
	}

	m.Record(http.StatusOK, 10*time.Millisecond)
	m.Record(http.StatusOK, 20*time.Millisecond)
	m.Record(http.StatusTooManyRequests, 1*time.Millisecond)
	m.Record(http.StatusBadGateway, 50*time.Millisecond)

	snap := m.Snapshot()
	if snap.TotalRequests != 4 {
		t.Fatalf("expected 4 total requests, got %d", snap.TotalRequests)
	}
	if snap.SampleCount != 4 {
		t.Fatalf("expected 4 samples, got %d", snap.SampleCount)
	}

	expected := map[int]int64{
		http.StatusOK:              2,
		http.StatusTooManyRequests: 1,
		http.StatusBadGateway:      1,
	}
	for code, want := range expected {
		if got := snap.StatusCounts[code]; got != want {
			t.Fatalf("status %d: expected %d, got %d", code, want, got)
		}
	}
	if len(snap.StatusCounts) != len(expected) {
		t.Fatalf("expected %d distinct status codes, got %d", len(expected), len(snap.StatusCounts))
	}
}

func TestMetricsRollingWindowEviction(t *testing.T) {
	m, err := NewMetrics(5)
	if err != nil {
		t.Fatal(err)
	}

	// Record 10 samples (1ms..10ms) into a window of size 5.
	// The oldest 5 (1ms..5ms) should be evicted; only 6ms..10ms remain.
	for i := 1; i <= 10; i++ {
		m.Record(http.StatusOK, time.Duration(i)*time.Millisecond)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 10 {
		t.Fatalf("expected 10 total requests, got %d", snap.TotalRequests)
	}
	if snap.SampleCount != 5 {
		t.Fatalf("expected 5 retained samples, got %d", snap.SampleCount)
	}
	if snap.P50 != 8*time.Millisecond {
		t.Fatalf("expected P50=8ms, got %v", snap.P50)
	}
	if snap.P95 != 10*time.Millisecond {
		t.Fatalf("expected P95=10ms, got %v", snap.P95)
	}
	if snap.P99 != 10*time.Millisecond {
		t.Fatalf("expected P99=10ms, got %v", snap.P99)
	}
}

func TestMetricsChronologicalCopyAfterWrap(t *testing.T) {
	m, err := NewMetrics(4)
	if err != nil {
		t.Fatal(err)
	}

	// Partially filled (no wrap yet).
	m.Record(http.StatusOK, 1*time.Millisecond)
	m.Record(http.StatusOK, 2*time.Millisecond)
	m.mu.RLock()
	got := m.copySamplesLocked()
	m.mu.RUnlock()
	want := []time.Duration{1 * time.Millisecond, 2 * time.Millisecond}
	if !slices.Equal(got, want) {
		t.Fatalf("before full: expected %v, got %v", want, got)
	}

	// Exactly full (nextIndex wrapped to 0).
	m.Record(http.StatusOK, 3*time.Millisecond)
	m.Record(http.StatusOK, 4*time.Millisecond)
	m.mu.RLock()
	got = m.copySamplesLocked()
	m.mu.RUnlock()
	want = []time.Duration{
		1 * time.Millisecond,
		2 * time.Millisecond,
		3 * time.Millisecond,
		4 * time.Millisecond,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("at full: expected %v, got %v", want, got)
	}

	// Wrapped past index 0 (oldest samples 1ms and 2ms overwritten by 5ms and 6ms).
	m.Record(http.StatusOK, 5*time.Millisecond)
	m.Record(http.StatusOK, 6*time.Millisecond)
	m.mu.RLock()
	got = m.copySamplesLocked()
	m.mu.RUnlock()
	want = []time.Duration{
		3 * time.Millisecond,
		4 * time.Millisecond,
		5 * time.Millisecond,
		6 * time.Millisecond,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("after wrap: expected %v, got %v", want, got)
	}
}

func TestMetricsPercentiles(t *testing.T) {
	t.Run("single sample", func(t *testing.T) {
		m, err := NewMetrics(10)
		if err != nil {
			t.Fatal(err)
		}

		m.Record(http.StatusOK, 42*time.Millisecond)
		snap := m.Snapshot()
		if snap.P50 != 42*time.Millisecond || snap.P95 != 42*time.Millisecond || snap.P99 != 42*time.Millisecond {
			t.Fatalf("expected all percentiles to be 42ms, got p50=%v p95=%v p99=%v", snap.P50, snap.P95, snap.P99)
		}
	})

	t.Run("unsorted input", func(t *testing.T) {
		m, err := NewMetrics(10)
		if err != nil {
			t.Fatal(err)
		}

		for _, ms := range []int{50, 10, 40, 20, 30} {
			m.Record(http.StatusOK, time.Duration(ms)*time.Millisecond)
		}

		snap := m.Snapshot()
		if snap.P50 != 30*time.Millisecond {
			t.Fatalf("expected P50=30ms, got %v", snap.P50)
		}
		if snap.P95 != 50*time.Millisecond {
			t.Fatalf("expected P95=50ms, got %v", snap.P95)
		}
		if snap.P99 != 50*time.Millisecond {
			t.Fatalf("expected P99=50ms, got %v", snap.P99)
		}
	})

	t.Run("100 samples", func(t *testing.T) {
		m, err := NewMetrics(100)
		if err != nil {
			t.Fatal(err)
		}

		// Record 100ms down to 1ms to ensure Snapshot sorts a copy.
		for i := 100; i >= 1; i-- {
			m.Record(http.StatusOK, time.Duration(i)*time.Millisecond)
		}

		snap := m.Snapshot()
		if snap.P50 != 50*time.Millisecond {
			t.Fatalf("expected P50=50ms, got %v", snap.P50)
		}
		if snap.P95 != 95*time.Millisecond {
			t.Fatalf("expected P95=95ms, got %v", snap.P95)
		}
		if snap.P99 != 99*time.Millisecond {
			t.Fatalf("expected P99=99ms, got %v", snap.P99)
		}
	})

	t.Run("negative latency clamped to zero", func(t *testing.T) {
		m, err := NewMetrics(5)
		if err != nil {
			t.Fatal(err)
		}

		m.Record(http.StatusOK, -5*time.Millisecond)
		snap := m.Snapshot()
		if snap.P50 != 0 || snap.P95 != 0 || snap.P99 != 0 {
			t.Fatalf("expected negative latency to clamp to 0, got p50=%v p95=%v p99=%v", snap.P50, snap.P95, snap.P99)
		}
	})
}

func TestMetricsSnapshotIsolation(t *testing.T) {
	m, err := NewMetrics(10)
	if err != nil {
		t.Fatal(err)
	}

	m.Record(http.StatusOK, 15*time.Millisecond)
	snap := m.Snapshot()
	snap.StatusCounts[http.StatusOK] = 999
	snap.StatusCounts[http.StatusInternalServerError] = 123

	fresh := m.Snapshot()
	if fresh.StatusCounts[http.StatusOK] != 1 {
		t.Fatalf("expected internal 200 count to stay 1, got %d", fresh.StatusCounts[http.StatusOK])
	}
	if _, exists := fresh.StatusCounts[http.StatusInternalServerError]; exists {
		t.Fatal("mutating snapshot map leaked into internal metrics state")
	}
}

func TestMetricsConcurrency(t *testing.T) {
	const (
		windowSize = 100
		writers    = 20
		perWriter  = 50
		readers    = 5
	)

	m, err := NewMetrics(windowSize)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	statuses := []int{http.StatusOK, http.StatusTooManyRequests, http.StatusBadGateway}

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				status := statuses[(id+i)%len(statuses)]
				m.Record(status, time.Duration(i+1)*time.Millisecond)
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				snap := m.Snapshot()
				if snap.SampleCount > windowSize {
					t.Errorf("sample count %d exceeded window size %d", snap.SampleCount, windowSize)
				}
			}
		}()
	}

	wg.Wait()

	final := m.Snapshot()
	wantTotal := int64(writers * perWriter)
	if final.TotalRequests != wantTotal {
		t.Fatalf("expected %d total requests, got %d", wantTotal, final.TotalRequests)
	}

	var statusSum int64
	for _, c := range final.StatusCounts {
		statusSum += c
	}
	if statusSum != wantTotal {
		t.Fatalf("expected status count sum %d, got %d", wantTotal, statusSum)
	}

	if final.SampleCount != windowSize {
		t.Fatalf("expected sample count capped at %d, got %d", windowSize, final.SampleCount)
	}
}
