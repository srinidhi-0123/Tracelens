package metrics

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultBottleneckThreshold is the p95 latency threshold above which an
	// endpoint is flagged as a bottleneck.
	DefaultBottleneckThreshold = 500 * time.Millisecond

	// DefaultMinBottleneckSamples is the minimum number of retained latency
	// samples required before an endpoint can be flagged as a bottleneck.
	// With 20 samples, p95 is the 19th value rather than a single max outlier.
	DefaultMinBottleneckSamples = 20

	// DefaultMaxEndpoints caps the number of distinct endpoints tracked to
	// avoid unbounded memory growth from high-cardinality request paths.
	DefaultMaxEndpoints = 100
)

// EndpointStatus summarizes bounded rolling latency metrics and bottleneck
// state for a single endpoint.
type EndpointStatus struct {
	Endpoint      string
	TotalRequests int64
	SampleCount   int
	P50           time.Duration
	P95           time.Duration
	P99           time.Duration
	IsBottleneck  bool
}

// RecordEndpoint records a request in both global metrics and the bounded
// rolling window for the normalized endpoint path. If maxEndpoints has already
// been reached for unseen endpoints, the request is still counted globally.
func (m *Metrics) RecordEndpoint(endpoint string, statusCode int, latency time.Duration) {
	m.Record(statusCode, latency)

	endpoint = normalizeEndpointPath(endpoint)

	ep := m.getOrCreateEndpoint(endpoint)
	if ep != nil {
		ep.Record(statusCode, latency)
	}
}

// normalizeEndpointPath replaces purely numeric path segments with ":id"
// so dynamic routes like /users/101 and /users/102 share one endpoint bucket.
func normalizeEndpointPath(path string) string {
	if path == "" || path == "/" {
		return "/"
	}

	parts := strings.Split(path, "/")
	for i, part := range parts {
		if isNumericSegment(part) {
			parts[i] = ":id"
		}
	}

	return strings.Join(parts, "/")
}

func isNumericSegment(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (m *Metrics) getOrCreateEndpoint(endpoint string) *Metrics {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.endpoints == nil {
		m.endpoints = make(map[string]*Metrics)
	}

	if ep, exists := m.endpoints[endpoint]; exists {
		return ep
	}

	if len(m.endpoints) >= m.maxEndpoints {
		return nil
	}

	ep, err := NewMetrics(m.windowSize)
	if err != nil {
		return nil
	}
	m.endpoints[endpoint] = ep
	return ep
}

// DetectBottlenecks evaluates all tracked endpoints and flags any endpoint
// whose retained sample count is at least minSamples and whose p95 latency
// exceeds threshold. Results are sorted by endpoint name.
func (m *Metrics) DetectBottlenecks(threshold time.Duration, minSamples int) ([]EndpointStatus, error) {
	if threshold <= 0 {
		return nil, fmt.Errorf("bottleneck threshold must be greater than 0")
	}
	if minSamples < 1 {
		return nil, fmt.Errorf("minimum samples must be at least 1")
	}

	type entry struct {
		name    string
		metrics *Metrics
	}

	// Copy endpoint pointers under the read lock, then snapshot each endpoint
	// outside the outer lock so sorting never blocks concurrent writers.
	m.mu.RLock()
	entries := make([]entry, 0, len(m.endpoints))
	for name, ep := range m.endpoints {
		entries = append(entries, entry{name: name, metrics: ep})
	}
	m.mu.RUnlock()

	results := make([]EndpointStatus, 0, len(entries))
	for _, e := range entries {
		snap := e.metrics.Snapshot()
		results = append(results, EndpointStatus{
			Endpoint:      e.name,
			TotalRequests: snap.TotalRequests,
			SampleCount:   snap.SampleCount,
			P50:           snap.P50,
			P95:           snap.P95,
			P99:           snap.P99,
			IsBottleneck:  snap.SampleCount >= minSamples && snap.P95 > threshold,
		})
	}

	slices.SortFunc(results, func(a, b EndpointStatus) int {
		return strings.Compare(a.Endpoint, b.Endpoint)
	})

	return results, nil
}
