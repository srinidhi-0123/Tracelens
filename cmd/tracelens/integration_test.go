package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"tracelens/internal/circuitbreaker"
	"tracelens/internal/metrics"
	"tracelens/internal/ratelimiter"
)

type integrationOptions struct {
	backendURL       *url.URL
	responseTimeout  time.Duration
	limiterCapacity  float64
	limiterRefill    float64
	breakerThreshold int
	breakerTimeout   time.Duration
}

type integrationStack struct {
	proxyServer *httptest.Server
	client      *http.Client
	metrics     *metrics.Metrics
	breaker     *circuitbreaker.CircuitBreaker
}

func newIntegrationStack(t *testing.T, opts integrationOptions) *integrationStack {
	t.Helper()

	if opts.responseTimeout == 0 {
		opts.responseTimeout = 2 * time.Second
	}
	if opts.limiterCapacity == 0 {
		opts.limiterCapacity = 10
	}
	if opts.limiterRefill == 0 {
		opts.limiterRefill = 0.0001
	}
	if opts.breakerThreshold == 0 {
		opts.breakerThreshold = circuitbreaker.DefaultFailureThreshold
	}
	if opts.breakerTimeout == 0 {
		opts.breakerTimeout = circuitbreaker.DefaultOpenTimeout
	}

	proxy := httputil.NewSingleHostReverseProxy(opts.backendURL)
	proxy.Transport = &http.Transport{
		ResponseHeaderTimeout: opts.responseTimeout,
	}

	limiter := ratelimiter.NewLimiter(opts.limiterCapacity, opts.limiterRefill)

	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}

	cb, err := circuitbreaker.New(opts.breakerThreshold, opts.breakerTimeout)
	if err != nil {
		t.Fatal(err)
	}

	mux := newServerMux(proxy, limiter, m, cb, "../../dashboard")
	proxyServer := httptest.NewServer(mux)
	t.Cleanup(proxyServer.Close)

	return &integrationStack{
		proxyServer: proxyServer,
		client:      proxyServer.Client(),
		metrics:     m,
		breaker:     cb,
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (s *integrationStack) doGet(t *testing.T, path string) (int, http.Header, string) {
	t.Helper()
	resp, err := s.client.Get(s.proxyServer.URL + path)
	if err != nil {
		t.Fatalf("GET %s failed: %v", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading body for GET %s failed: %v", path, err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

func (s *integrationStack) fetchMetrics(t *testing.T) metricsResponse {
	t.Helper()
	code, headers, body := s.doGet(t, "/metrics")
	if code != http.StatusOK {
		t.Fatalf("GET /metrics: expected 200, got %d (%s)", code, body)
	}
	if ct := headers.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("GET /metrics: expected Content-Type application/json, got %q", ct)
	}
	var out metricsResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("GET /metrics: invalid JSON %q: %v", body, err)
	}
	return out
}

func (s *integrationStack) fetchBottlenecks(t *testing.T) []bottleneckResponse {
	t.Helper()
	code, headers, body := s.doGet(t, "/bottlenecks")
	if code != http.StatusOK {
		t.Fatalf("GET /bottlenecks: expected 200, got %d (%s)", code, body)
	}
	if ct := headers.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("GET /bottlenecks: expected Content-Type application/json, got %q", ct)
	}
	var out []bottleneckResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("GET /bottlenecks: invalid JSON %q: %v", body, err)
	}
	return out
}

func TestIntegrationSuccessfulForwarding(t *testing.T) {
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalls.Add(1)
		w.Header().Set("X-Backend", "mock-ok")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello integration"))
	}))
	t.Cleanup(backend.Close)

	stack := newIntegrationStack(t, integrationOptions{
		backendURL: mustParseURL(t, backend.URL),
	})

	code, headers, body := stack.doGet(t, "/hello")
	if code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", code)
	}
	if body != "hello integration" {
		t.Fatalf("expected body %q, got %q", "hello integration", body)
	}
	if headers.Get("X-Backend") != "mock-ok" {
		t.Fatalf("expected forwarded header X-Backend=mock-ok, got %q", headers.Get("X-Backend"))
	}
	if backendCalls.Load() != 1 {
		t.Fatalf("expected 1 backend call, got %d", backendCalls.Load())
	}

	m := stack.fetchMetrics(t)
	if m.TotalRequests != 1 || m.SampleCount != 1 || m.StatusCounts[http.StatusOK] != 1 {
		t.Fatalf("unexpected metrics after single request: %+v", m)
	}
}

func TestIntegrationRateLimiting(t *testing.T) {
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)

	stack := newIntegrationStack(t, integrationOptions{
		backendURL:      mustParseURL(t, backend.URL),
		limiterCapacity: 2,
		limiterRefill:   0.0001,
	})

	wantCodes := []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests}
	for i, want := range wantCodes {
		code, _, _ := stack.doGet(t, "/hello")
		if code != want {
			t.Fatalf("request %d: expected HTTP %d, got %d", i+1, want, code)
		}
	}

	if backendCalls.Load() != 2 {
		t.Fatalf("expected 2 forwarded requests, got %d", backendCalls.Load())
	}
	if stack.breaker.State() != circuitbreaker.StateClosed {
		t.Fatalf("expected circuit to stay CLOSED after 429, got %s", stack.breaker.State())
	}

	m := stack.fetchMetrics(t)
	if m.TotalRequests != 3 || m.SampleCount != 3 {
		t.Fatalf("expected total=3 samples=3, got %+v", m)
	}
	if m.StatusCounts[http.StatusOK] != 2 || m.StatusCounts[http.StatusTooManyRequests] != 1 {
		t.Fatalf("expected status counts 200:2, 429:1, got %v", m.StatusCounts)
	}
}

func TestIntegrationUpstreamTimeoutAndFailure(t *testing.T) {
	t.Run("upstream timeout returns 502 and records latency", func(t *testing.T) {
		release := make(chan struct{})
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		// LIFO cleanup: close release first so the handler exits before backend.Close waits.
		t.Cleanup(backend.Close)
		t.Cleanup(func() { close(release) })

		stack := newIntegrationStack(t, integrationOptions{
			backendURL:       mustParseURL(t, backend.URL),
			responseTimeout:  30 * time.Millisecond,
			breakerThreshold: 1,
		})

		code, _, _ := stack.doGet(t, "/timeout")
		if code != http.StatusBadGateway {
			t.Fatalf("expected HTTP 502 on upstream timeout, got %d", code)
		}
		if stack.breaker.State() != circuitbreaker.StateOpen {
			t.Fatalf("expected circuit breaker OPEN after upstream timeout, got %s", stack.breaker.State())
		}

		m := stack.fetchMetrics(t)
		if m.TotalRequests != 1 || m.SampleCount != 1 || m.StatusCounts[http.StatusBadGateway] != 1 {
			t.Fatalf("unexpected metrics after timeout: %+v", m)
		}
		if m.P95Ms < 20 {
			t.Fatalf("expected timeout latency to be recorded (>= 20ms), got %v ms", m.P95Ms)
		}
	})

	t.Run("unavailable upstream returns 502 and records failure", func(t *testing.T) {
		deadBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := mustParseURL(t, deadBackend.URL)
		deadBackend.Close()

		stack := newIntegrationStack(t, integrationOptions{
			backendURL: deadURL,
		})

		code, _, _ := stack.doGet(t, "/down")
		if code != http.StatusBadGateway {
			t.Fatalf("expected HTTP 502 on closed upstream, got %d", code)
		}

		m := stack.fetchMetrics(t)
		if m.TotalRequests != 1 || m.SampleCount != 1 || m.StatusCounts[http.StatusBadGateway] != 1 {
			t.Fatalf("unexpected metrics after failure: %+v", m)
		}
	})
}

func TestIntegrationCircuitBreakerOpens503(t *testing.T) {
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(backend.Close)

	stack := newIntegrationStack(t, integrationOptions{
		backendURL:       mustParseURL(t, backend.URL),
		breakerThreshold: 3,
		breakerTimeout:   10 * time.Second,
	})

	wantCodes := []int{
		http.StatusInternalServerError,
		http.StatusInternalServerError,
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
	}
	for i, want := range wantCodes {
		code, _, _ := stack.doGet(t, "/fail")
		if code != want {
			t.Fatalf("request %d: expected HTTP %d, got %d", i+1, want, code)
		}
	}

	if backendCalls.Load() != 3 {
		t.Fatalf("expected backend to be called 3 times before opening, got %d", backendCalls.Load())
	}
	if stack.breaker.State() != circuitbreaker.StateOpen {
		t.Fatalf("expected circuit OPEN, got %s", stack.breaker.State())
	}

	// Telemetry API must stay reachable even while the circuit breaker is OPEN.
	m := stack.fetchMetrics(t)
	if m.TotalRequests != 4 || m.SampleCount != 4 {
		t.Fatalf("expected total=4 samples=4, got %+v", m)
	}
	if m.StatusCounts[http.StatusInternalServerError] != 3 || m.StatusCounts[http.StatusServiceUnavailable] != 1 {
		t.Fatalf("expected status counts 500:3, 503:1, got %v", m.StatusCounts)
	}
}

func TestIntegrationMetricsReflectTraffic(t *testing.T) {
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalls.Add(1)
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/err":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(backend.Close)

	stack := newIntegrationStack(t, integrationOptions{
		backendURL:       mustParseURL(t, backend.URL),
		limiterCapacity:  20,
		breakerThreshold: 5,
	})

	requests := []struct {
		path string
		want int
	}{
		{"/users/101", http.StatusOK},
		{"/users/102", http.StatusOK},
		{"/missing", http.StatusNotFound},
		{"/err", http.StatusInternalServerError},
	}
	for _, tc := range requests {
		code, _, _ := stack.doGet(t, tc.path)
		if code != tc.want {
			t.Fatalf("GET %s: expected HTTP %d, got %d", tc.path, tc.want, code)
		}
	}

	// Dashboard route must stay reachable and must not hit the backend or metrics.
	dashCode, _, dashBody := stack.doGet(t, "/dashboard")
	if dashCode != http.StatusOK || len(dashBody) == 0 {
		t.Fatalf("GET /dashboard: expected 200 with HTML body, got %d", dashCode)
	}

	// Repeated /metrics and /bottlenecks scrapes must not increment request counts.
	m1 := stack.fetchMetrics(t)
	m2 := stack.fetchMetrics(t)
	if m1.TotalRequests != 4 || m2.TotalRequests != 4 || m2.SampleCount != 4 {
		t.Fatalf("expected metrics to stay at 4 across scrapes, got m1=%+v m2=%+v", m1, m2)
	}
	if m2.StatusCounts[http.StatusOK] != 2 ||
		m2.StatusCounts[http.StatusNotFound] != 1 ||
		m2.StatusCounts[http.StatusInternalServerError] != 1 ||
		len(m2.StatusCounts) != 3 {
		t.Fatalf("unexpected status counts: %v", m2.StatusCounts)
	}

	endpoints := stack.fetchBottlenecks(t)
	if len(endpoints) != 3 {
		t.Fatalf("expected 3 normalized endpoints, got %d (%+v)", len(endpoints), endpoints)
	}
	byPath := make(map[string]bottleneckResponse, len(endpoints))
	for _, ep := range endpoints {
		byPath[ep.Endpoint] = ep
	}
	if ep := byPath["/users/:id"]; ep.TotalRequests != 2 || ep.SampleCount != 2 {
		t.Fatalf("expected /users/:id to group 101 & 102, got %+v", ep)
	}
	if ep := byPath["/missing"]; ep.TotalRequests != 1 {
		t.Fatalf("expected /missing count=1, got %+v", ep)
	}
	if ep := byPath["/err"]; ep.TotalRequests != 1 {
		t.Fatalf("expected /err count=1, got %+v", ep)
	}
	if backendCalls.Load() != 4 {
		t.Fatalf("expected 4 backend calls (API/dashboard excluded), got %d", backendCalls.Load())
	}
}

func TestIntegrationBottleneckDetection(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			timer := time.NewTimer(600 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)

	stack := newIntegrationStack(t, integrationOptions{
		backendURL:       mustParseURL(t, backend.URL),
		responseTimeout:  3 * time.Second,
		limiterCapacity:  50,
		limiterRefill:    0.0001,
		breakerThreshold: 5,
	})

	const samplesPerEndpoint = metrics.DefaultMinBottleneckSamples
	var wg sync.WaitGroup
	errCh := make(chan string, samplesPerEndpoint*2)

	sendMany := func(path string) {
		for i := 0; i < samplesPerEndpoint; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := stack.client.Get(stack.proxyServer.URL + path)
				if err != nil {
					errCh <- path + ": " + err.Error()
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					errCh <- path + ": unexpected status " + resp.Status
				}
			}()
		}
	}

	sendMany("/fast")
	sendMany("/slow")
	wg.Wait()
	close(errCh)

	for msg := range errCh {
		t.Fatal(msg)
	}

	endpoints := stack.fetchBottlenecks(t)
	if len(endpoints) != 2 {
		t.Fatalf("expected 2 endpoints, got %d (%+v)", len(endpoints), endpoints)
	}

	byPath := make(map[string]bottleneckResponse, len(endpoints))
	for _, ep := range endpoints {
		byPath[ep.Endpoint] = ep
	}

	fast := byPath["/fast"]
	if fast.SampleCount != samplesPerEndpoint || fast.TotalRequests != samplesPerEndpoint || fast.IsBottleneck {
		t.Fatalf("expected /fast to be healthy with %d samples, got %+v", samplesPerEndpoint, fast)
	}

	slow := byPath["/slow"]
	if slow.SampleCount != samplesPerEndpoint || slow.TotalRequests != samplesPerEndpoint || !slow.IsBottleneck {
		t.Fatalf("expected /slow to be flagged as bottleneck with %d samples, got %+v", samplesPerEndpoint, slow)
	}
	if slow.P95Ms <= 500 {
		t.Fatalf("expected /slow p95_ms > 500, got %v", slow.P95Ms)
	}
}
