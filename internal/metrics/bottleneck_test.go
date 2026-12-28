package metrics

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestDetectBottlenecksValidation(t *testing.T) {
	m, err := NewMetrics(50)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := m.DetectBottlenecks(0, DefaultMinBottleneckSamples); err == nil {
		t.Fatal("expected error for zero threshold")
	}
	if _, err := m.DetectBottlenecks(-time.Millisecond, DefaultMinBottleneckSamples); err == nil {
		t.Fatal("expected error for negative threshold")
	}
	if _, err := m.DetectBottlenecks(DefaultBottleneckThreshold, 0); err == nil {
		t.Fatal("expected error for zero minSamples")
	}
	if _, err := m.DetectBottlenecks(DefaultBottleneckThreshold, -5); err == nil {
		t.Fatal("expected error for negative minSamples")
	}
}

func TestDetectBottlenecksHealthySlowAndInsufficient(t *testing.T) {
	m, err := NewMetrics(100)
	if err != nil {
		t.Fatal(err)
	}

	// Healthy endpoint: 20 samples all well below 500ms.
	for i := 0; i < 20; i++ {
		m.RecordEndpoint("/healthy", http.StatusOK, 100*time.Millisecond)
	}

	// Boundary endpoint: 20 samples exactly at 500ms (must NOT be flagged since p95 must exceed threshold).
	for i := 0; i < 20; i++ {
		m.RecordEndpoint("/boundary", http.StatusOK, DefaultBottleneckThreshold)
	}

	// Slow endpoint: 20 samples where p95 is 600ms (> 500ms).
	for i := 0; i < 18; i++ {
		m.RecordEndpoint("/slow", http.StatusOK, 100*time.Millisecond)
	}
	m.RecordEndpoint("/slow", http.StatusOK, 600*time.Millisecond)
	m.RecordEndpoint("/slow", http.StatusOK, 700*time.Millisecond)

	// Insufficient samples endpoint: very slow (2s), but only 5 samples (< 20).
	for i := 0; i < 5; i++ {
		m.RecordEndpoint("/warmup", http.StatusOK, 2*time.Second)
	}

	statuses, err := m.DetectBottlenecks(DefaultBottleneckThreshold, DefaultMinBottleneckSamples)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(statuses) != 4 {
		t.Fatalf("expected 4 endpoints, got %d (%+v)", len(statuses), statuses)
	}

	// Results are sorted alphabetically by endpoint name.
	byName := make(map[string]EndpointStatus, len(statuses))
	for _, s := range statuses {
		byName[s.Endpoint] = s
	}

	if s := byName["/healthy"]; s.IsBottleneck || s.P95 != 100*time.Millisecond || s.SampleCount != 20 {
		t.Fatalf("unexpected /healthy status: %+v", s)
	}
	if s := byName["/boundary"]; s.IsBottleneck || s.P95 != DefaultBottleneckThreshold || s.SampleCount != 20 {
		t.Fatalf("expected /boundary not to be flagged at exact threshold: %+v", s)
	}
	if s := byName["/slow"]; !s.IsBottleneck || s.P95 != 600*time.Millisecond || s.SampleCount != 20 {
		t.Fatalf("expected /slow to be flagged as bottleneck with p95=600ms: %+v", s)
	}
	if s := byName["/warmup"]; s.IsBottleneck || s.SampleCount != 5 || s.P95 != 2*time.Second {
		t.Fatalf("expected /warmup not to be flagged with insufficient samples: %+v", s)
	}

	// Global metrics must still include every recorded request across all endpoints.
	global := m.Snapshot()
	if global.TotalRequests != 65 {
		t.Fatalf("expected global TotalRequests=65, got %d", global.TotalRequests)
	}
	if global.StatusCounts[http.StatusOK] != 65 {
		t.Fatalf("expected global 200 count=65, got %d", global.StatusCounts[http.StatusOK])
	}
}

func TestDetectBottlenecksConfigurableThreshold(t *testing.T) {
	m, err := NewMetrics(50)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 10; i++ {
		m.RecordEndpoint("/api", http.StatusOK, 150*time.Millisecond)
	}

	// Under default 500ms / 20 samples: not flagged.
	statuses, err := m.DetectBottlenecks(DefaultBottleneckThreshold, DefaultMinBottleneckSamples)
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].IsBottleneck {
		t.Fatalf("expected /api not to be flagged with default config: %+v", statuses[0])
	}

	// Under stricter 100ms / 10 samples: flagged.
	statuses, err = m.DetectBottlenecks(100*time.Millisecond, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !statuses[0].IsBottleneck {
		t.Fatalf("expected /api to be flagged with 100ms threshold and 10 minSamples: %+v", statuses[0])
	}
}

func TestDetectBottlenecksBoundedEndpoints(t *testing.T) {
	m, err := NewMetrics(10)
	if err != nil {
		t.Fatal(err)
	}
	m.maxEndpoints = 2

	m.RecordEndpoint("/a", http.StatusOK, 10*time.Millisecond)
	m.RecordEndpoint("/b", http.StatusOK, 20*time.Millisecond)
	m.RecordEndpoint("/c", http.StatusOK, 30*time.Millisecond)

	statuses, err := m.DetectBottlenecks(DefaultBottleneckThreshold, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 {
		t.Fatalf("expected endpoint tracking capped at 2, got %d (%+v)", len(statuses), statuses)
	}

	// Global metrics must still count /c.
	global := m.Snapshot()
	if global.TotalRequests != 3 {
		t.Fatalf("expected global TotalRequests=3, got %d", global.TotalRequests)
	}
}

func TestDetectBottlenecksRollingWindowRecovery(t *testing.T) {
	// Small window of 5 verifies old slow samples are evicted by newer fast ones.
	m, err := NewMetrics(5)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 5; i++ {
		m.RecordEndpoint("/flaky", http.StatusOK, 800*time.Millisecond)
	}

	statuses, err := m.DetectBottlenecks(DefaultBottleneckThreshold, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !statuses[0].IsBottleneck {
		t.Fatalf("expected /flaky to be a bottleneck initially: %+v", statuses[0])
	}

	// 5 fast samples overwrite all 5 slow samples in the circular buffer.
	for i := 0; i < 5; i++ {
		m.RecordEndpoint("/flaky", http.StatusOK, 50*time.Millisecond)
	}

	statuses, err = m.DetectBottlenecks(DefaultBottleneckThreshold, 5)
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].IsBottleneck {
		t.Fatalf("expected /flaky to recover after slow samples evicted: %+v", statuses[0])
	}
	if statuses[0].TotalRequests != 10 || statuses[0].SampleCount != 5 {
		t.Fatalf("expected TotalRequests=10 and SampleCount=5, got %+v", statuses[0])
	}
}

func TestDetectBottlenecksConcurrency(t *testing.T) {
	m, err := NewMetrics(50)
	if err != nil {
		t.Fatal(err)
	}

	endpoints := []string{"/a", "/b", "/c"}
	var wg sync.WaitGroup

	for w := 0; w < 10; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				ep := endpoints[(id+i)%len(endpoints)]
				m.RecordEndpoint(ep, http.StatusOK, time.Duration(i+1)*10*time.Millisecond)
			}
		}(w)
	}

	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := m.DetectBottlenecks(DefaultBottleneckThreshold, 5); err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			}
		}()
	}

	wg.Wait()

	global := m.Snapshot()
	if global.TotalRequests != 300 {
		t.Fatalf("expected 300 global requests, got %d", global.TotalRequests)
	}

	statuses, err := m.DetectBottlenecks(DefaultBottleneckThreshold, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != len(endpoints) {
		t.Fatalf("expected %d endpoints, got %d", len(endpoints), len(statuses))
	}

	var total int64
	for _, s := range statuses {
		total += s.TotalRequests
		if s.SampleCount > 50 {
			t.Fatalf("endpoint %s exceeded window size: %d", s.Endpoint, s.SampleCount)
		}
	}
	if total != 300 {
		t.Fatalf("expected per-endpoint totals to sum to 300, got %d", total)
	}
}

func TestNormalizeEndpointPath(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"", "/"},
		{"/", "/"},
		{"/hello", "/hello"},
		{"/users/101", "/users/:id"},
		{"/users/102", "/users/:id"},
		{"/products/45", "/products/:id"},
		{"/products/99", "/products/:id"},
		{"/users/101/orders/55", "/users/:id/orders/:id"},
		{"/api/v1/users/101", "/api/v1/users/:id"},
	}

	for _, tc := range cases {
		if got := normalizeEndpointPath(tc.input); got != tc.want {
			t.Fatalf("normalizeEndpointPath(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestRecordEndpointGroupsDynamicPaths(t *testing.T) {
	m, err := NewMetrics(50)
	if err != nil {
		t.Fatal(err)
	}

	// Group /users/101 and /users/102 under /users/:id (10 + 10 = 20 samples).
	for i := 0; i < 10; i++ {
		m.RecordEndpoint("/users/101", http.StatusOK, 600*time.Millisecond)
		m.RecordEndpoint("/users/102", http.StatusOK, 650*time.Millisecond)
	}

	// Group /products/45 and /products/99 under /products/:id (10 + 10 = 20 samples).
	for i := 0; i < 10; i++ {
		m.RecordEndpoint("/products/45", http.StatusOK, 50*time.Millisecond)
		m.RecordEndpoint("/products/99", http.StatusOK, 80*time.Millisecond)
	}

	statuses, err := m.DetectBottlenecks(DefaultBottleneckThreshold, DefaultMinBottleneckSamples)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 {
		t.Fatalf("expected 2 normalized endpoints, got %d (%+v)", len(statuses), statuses)
	}

	if statuses[0].Endpoint != "/products/:id" || statuses[0].TotalRequests != 20 || statuses[0].IsBottleneck {
		t.Fatalf("unexpected /products/:id status: %+v", statuses[0])
	}
	if statuses[1].Endpoint != "/users/:id" || statuses[1].TotalRequests != 20 || !statuses[1].IsBottleneck {
		t.Fatalf("unexpected /users/:id status: %+v", statuses[1])
	}

	// Global metrics remain unchanged and count every request.
	global := m.Snapshot()
	if global.TotalRequests != 40 {
		t.Fatalf("expected global TotalRequests=40, got %d", global.TotalRequests)
	}
}
