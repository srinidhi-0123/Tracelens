package main

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
	"tracelens/internal/circuitbreaker"
	"tracelens/internal/metrics"
	"tracelens/internal/ratelimiter"
)

func newDefaultBreaker(t *testing.T) *circuitbreaker.CircuitBreaker {
	t.Helper()
	cb, err := circuitbreaker.New(circuitbreaker.DefaultFailureThreshold, circuitbreaker.DefaultOpenTimeout)
	if err != nil {
		t.Fatal(err)
	}
	return cb
}

type spyResponseWriter struct {
	header       http.Header
	writtenCodes []int
	body         []byte
}

func newSpyResponseWriter() *spyResponseWriter {
	return &spyResponseWriter{header: make(http.Header)}
}

func (s *spyResponseWriter) Header() http.Header {
	return s.header
}

func (s *spyResponseWriter) WriteHeader(code int) {
	s.writtenCodes = append(s.writtenCodes, code)
}

func (s *spyResponseWriter) Write(b []byte) (int, error) {
	s.body = append(s.body, b...)
	return len(b), nil
}

func TestStatusRecorder(t *testing.T) {
	t.Run("defaults to HTTP 200 before any write", func(t *testing.T) {
		spy := newSpyResponseWriter()
		rec := newStatusRecorder(spy)

		if rec.statusCode != http.StatusOK {
			t.Fatalf("expected default status 200, got %d", rec.statusCode)
		}
		if len(spy.writtenCodes) != 0 {
			t.Fatalf("expected no forwarded WriteHeader calls, got %v", spy.writtenCodes)
		}
	})

	t.Run("implicitly writes HTTP 200 on Write", func(t *testing.T) {
		spy := newSpyResponseWriter()
		rec := newStatusRecorder(spy)

		if _, err := rec.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
		if rec.statusCode != http.StatusOK {
			t.Fatalf("expected status 200, got %d", rec.statusCode)
		}
		if len(spy.writtenCodes) != 1 || spy.writtenCodes[0] != http.StatusOK {
			t.Fatalf("expected underlying WriteHeader([200]), got %v", spy.writtenCodes)
		}
		if string(spy.body) != "ok" {
			t.Fatalf("expected body %q, got %q", "ok", string(spy.body))
		}
	})

	t.Run("captures and forwards explicit status codes", func(t *testing.T) {
		for _, code := range []int{http.StatusCreated, http.StatusNotFound, http.StatusBadGateway} {
			spy := newSpyResponseWriter()
			rec := newStatusRecorder(spy)

			rec.WriteHeader(code)
			if rec.statusCode != code {
				t.Fatalf("expected recorded status %d, got %d", code, rec.statusCode)
			}
			if len(spy.writtenCodes) != 1 || spy.writtenCodes[0] != code {
				t.Fatalf("expected underlying WriteHeader([%d]), got %v", code, spy.writtenCodes)
			}
		}
	})

	t.Run("preserves first status code on duplicate WriteHeader", func(t *testing.T) {
		spy := newSpyResponseWriter()
		rec := newStatusRecorder(spy)

		rec.WriteHeader(http.StatusTooManyRequests)
		rec.WriteHeader(http.StatusOK)
		if rec.statusCode != http.StatusTooManyRequests {
			t.Fatalf("expected recorded status 429, got %d", rec.statusCode)
		}
		if len(spy.writtenCodes) != 1 || spy.writtenCodes[0] != http.StatusTooManyRequests {
			t.Fatalf("expected underlying WriteHeader([429]), got %v", spy.writtenCodes)
		}
	})

	t.Run("preserves implicit HTTP 200 if WriteHeader is called after Write", func(t *testing.T) {
		spy := newSpyResponseWriter()
		rec := newStatusRecorder(spy)

		if _, err := rec.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		rec.WriteHeader(http.StatusInternalServerError)
		if rec.statusCode != http.StatusOK {
			t.Fatalf("expected recorded status 200, got %d", rec.statusCode)
		}
		if len(spy.writtenCodes) != 1 || spy.writtenCodes[0] != http.StatusOK {
			t.Fatalf("expected underlying WriteHeader([200]), got %v", spy.writtenCodes)
		}
	})
}

func TestProxyHandlerSuccess(t *testing.T) {
	upstreamCalls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hello from backend"))
	}))
	defer backend.Close()

	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	limiter := ratelimiter.NewLimiter(5, 1)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, newDefaultBreaker(t))

	req := httptest.NewRequest(http.MethodGet, "/hello", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	if rec.Body.String() != "hello from backend" {
		t.Fatalf("expected backend body %q, got %q", "hello from backend", rec.Body.String())
	}
	if upstreamCalls != 1 {
		t.Fatalf("expected 1 upstream call, got %d", upstreamCalls)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 1 {
		t.Fatalf("expected totalRequests=1, got %d", snap.TotalRequests)
	}
	if snap.SampleCount != 1 {
		t.Fatalf("expected sampleCount=1, got %d", snap.SampleCount)
	}
	if snap.StatusCounts[http.StatusOK] != 1 || len(snap.StatusCounts) != 1 {
		t.Fatalf("expected statusCounts map[200:1], got %v", snap.StatusCounts)
	}
}

func TestProxyHandlerInvalidAddress(t *testing.T) {
	upstreamCalls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	limiter := ratelimiter.NewLimiter(5, 1)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, newDefaultBreaker(t))

	req := httptest.NewRequest(http.MethodGet, "/hello", nil)
	req.RemoteAddr = "invalid-address-without-port"
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400, got %d", rec.Code)
	}
	if upstreamCalls != 0 {
		t.Fatalf("expected 0 upstream calls, got %d", upstreamCalls)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 1 {
		t.Fatalf("expected totalRequests=1, got %d", snap.TotalRequests)
	}
	if snap.SampleCount != 1 {
		t.Fatalf("expected sampleCount=1, got %d", snap.SampleCount)
	}
	if snap.StatusCounts[http.StatusBadRequest] != 1 || len(snap.StatusCounts) != 1 {
		t.Fatalf("expected statusCounts map[400:1], got %v", snap.StatusCounts)
	}
}

func TestProxyHandlerRateLimit(t *testing.T) {
	upstreamCalls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	// Tiny refill rate prevents any token refill during the test for determinism.
	limiter := ratelimiter.NewLimiter(2, 0.0001)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, newDefaultBreaker(t))

	send := func() int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/hello", nil)
		req.RemoteAddr = "192.168.1.10:5000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := send(); code != http.StatusOK {
		t.Fatalf("request 1: expected HTTP 200, got %d", code)
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("request 2: expected HTTP 200, got %d", code)
	}
	if code := send(); code != http.StatusTooManyRequests {
		t.Fatalf("request 3: expected HTTP 429, got %d", code)
	}
	if upstreamCalls != 2 {
		t.Fatalf("expected 2 upstream calls, got %d", upstreamCalls)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 3 {
		t.Fatalf("expected totalRequests=3, got %d", snap.TotalRequests)
	}
	if snap.SampleCount != 3 {
		t.Fatalf("expected sampleCount=3, got %d", snap.SampleCount)
	}
	if snap.StatusCounts[http.StatusOK] != 2 || snap.StatusCounts[http.StatusTooManyRequests] != 1 || len(snap.StatusCounts) != 2 {
		t.Fatalf("expected statusCounts map[200:2 429:1], got %v", snap.StatusCounts)
	}
}

func TestProxyHandlerUpstreamFailure(t *testing.T) {
	// Start and immediately close a test server so proxying fails with HTTP 502.
	deadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL, err := url.Parse(deadServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	deadServer.Close()

	proxy := httputil.NewSingleHostReverseProxy(deadURL)
	limiter := ratelimiter.NewLimiter(5, 1)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, newDefaultBreaker(t))

	req := httptest.NewRequest(http.MethodGet, "/hello", nil)
	req.RemoteAddr = "10.0.0.1:4321"
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected HTTP 502, got %d", rec.Code)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 1 {
		t.Fatalf("expected totalRequests=1, got %d", snap.TotalRequests)
	}
	if snap.SampleCount != 1 {
		t.Fatalf("expected sampleCount=1, got %d", snap.SampleCount)
	}
	if snap.StatusCounts[http.StatusBadGateway] != 1 || len(snap.StatusCounts) != 1 {
		t.Fatalf("expected statusCounts map[502:1], got %v", snap.StatusCounts)
	}
}

func TestProxyHandlerTracksEndpointsSeparately(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	limiter := ratelimiter.NewLimiter(5, 1)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, newDefaultBreaker(t))

	send := func(path string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "10.0.0.5:8080"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := send("/hello"); code != http.StatusOK {
		t.Fatalf("expected 200 for /hello, got %d", code)
	}
	if code := send("/hello"); code != http.StatusOK {
		t.Fatalf("expected 200 for /hello, got %d", code)
	}
	if code := send("/items"); code != http.StatusOK {
		t.Fatalf("expected 200 for /items, got %d", code)
	}

	statuses, err := m.DetectBottlenecks(bottleneckThreshold, metrics.DefaultMinBottleneckSamples)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 {
		t.Fatalf("expected 2 tracked endpoints, got %d (%+v)", len(statuses), statuses)
	}
	if statuses[0].Endpoint != "/hello" || statuses[0].TotalRequests != 2 || statuses[0].IsBottleneck {
		t.Fatalf("unexpected /hello status: %+v", statuses[0])
	}
	if statuses[1].Endpoint != "/items" || statuses[1].TotalRequests != 1 || statuses[1].IsBottleneck {
		t.Fatalf("unexpected /items status: %+v", statuses[1])
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 3 || snap.StatusCounts[http.StatusOK] != 3 {
		t.Fatalf("expected global total=3 and status 200=3, got %+v", snap)
	}
}

func TestProxyHandlerClientErrorsDoNotTripCircuit(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	limiter := ratelimiter.NewLimiter(1, 0.0001)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := circuitbreaker.New(2, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, cb)

	send := func(remoteAddr string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/hello", nil)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// Trigger multiple 400s.
	for i := 0; i < 3; i++ {
		if code := send("bad-addr"); code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", code)
		}
	}

	// Consume client A's single token, then trigger multiple 429s.
	if code := send("10.0.0.1:1000"); code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	for i := 0; i < 3; i++ {
		if code := send("10.0.0.1:1000"); code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", code)
		}
	}

	if cb.State() != circuitbreaker.StateClosed {
		t.Fatalf("expected circuit to stay CLOSED after client errors, got %s", cb.State())
	}

	// Another client must still be allowed through.
	if code := send("10.0.0.2:1000"); code != http.StatusOK {
		t.Fatalf("expected 200 for healthy client, got %d", code)
	}
}

func TestProxyHandlerCircuitBreakerOpensAndRecovers(t *testing.T) {
	var upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusInternalServerError)
	var upstreamCalls atomic.Int32

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(int(upstreamStatus.Load()))
	}))
	defer backend.Close()

	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	limiter := ratelimiter.NewLimiter(20, 1)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := circuitbreaker.New(2, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(proxy, limiter, m, cb)

	send := func() int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api", nil)
		req.RemoteAddr = "10.0.0.9:9000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// 1 failure followed by an upstream 404 (healthy response) resets the counter.
	if code := send(); code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", code)
	}
	upstreamStatus.Store(http.StatusNotFound)
	if code := send(); code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", code)
	}
	if cb.State() != circuitbreaker.StateClosed {
		t.Fatalf("expected CLOSED after upstream 404 reset, got %s", cb.State())
	}

	// 2 consecutive 500s now trip the circuit OPEN.
	upstreamStatus.Store(http.StatusInternalServerError)
	if code := send(); code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", code)
	}
	if code := send(); code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", code)
	}
	if cb.State() != circuitbreaker.StateOpen {
		t.Fatalf("expected OPEN after 2 consecutive 500s, got %s", cb.State())
	}

	// While OPEN, request is rejected with 503 without calling upstream.
	callsBeforeOpen := upstreamCalls.Load()
	if code := send(); code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 while OPEN, got %d", code)
	}
	if upstreamCalls.Load() != callsBeforeOpen {
		t.Fatalf("expected upstream not to be called while OPEN")
	}

	// Wait for recovery timeout, restore backend health, and send a probe.
	time.Sleep(30 * time.Millisecond)
	upstreamStatus.Store(http.StatusOK)
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected 200 on HALF-OPEN probe, got %d", code)
	}
	if cb.State() != circuitbreaker.StateClosed {
		t.Fatalf("expected CLOSED after successful probe, got %s", cb.State())
	}

	// Subsequent requests continue to pass through.
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected 200 after recovery, got %d", code)
	}

	snap := m.Snapshot()
	if snap.TotalRequests != 7 {
		t.Fatalf("expected 7 total requests recorded, got %d", snap.TotalRequests)
	}
	if snap.StatusCounts[http.StatusServiceUnavailable] != 1 {
		t.Fatalf("expected 503 count of 1, got %v", snap.StatusCounts)
	}
	if snap.StatusCounts[http.StatusNotFound] != 1 {
		t.Fatalf("expected 404 count of 1, got %v", snap.StatusCounts)
	}
	if snap.StatusCounts[http.StatusInternalServerError] != 3 {
		t.Fatalf("expected 500 count of 3, got %v", snap.StatusCounts)
	}
	if snap.StatusCounts[http.StatusOK] != 2 {
		t.Fatalf("expected 200 count of 2, got %v", snap.StatusCounts)
	}
}

func TestProxyHandlerPanicReleasesHalfOpenProbe(t *testing.T) {
	shouldPanic := false
	panickingProxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldPanic {
			panic("boom")
		}
		w.WriteHeader(http.StatusInternalServerError)
	})

	limiter := ratelimiter.NewLimiter(10, 1)
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := circuitbreaker.New(1, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	handler := newProxyHandler(panickingProxy, limiter, m, cb)

	// Trip the circuit OPEN with 1 failure.
	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req.RemoteAddr = "10.0.0.7:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if cb.State() != circuitbreaker.StateOpen {
		t.Fatalf("expected OPEN, got %s", cb.State())
	}

	// Wait for HALF-OPEN and make the probe panic.
	time.Sleep(30 * time.Millisecond)
	shouldPanic = true
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic from proxy")
			}
		}()
		req2 := httptest.NewRequest(http.MethodGet, "/boom", nil)
		req2.RemoteAddr = "10.0.0.7:1234"
		handler.ServeHTTP(httptest.NewRecorder(), req2)
	}()

	// Probe slot must be released and breaker transitioned back to OPEN.
	if cb.State() != circuitbreaker.StateOpen {
		t.Fatalf("expected OPEN after panicked probe, got %s", cb.State())
	}

	// Wait for timeout again: a new probe must be allowed (not stuck forever).
	time.Sleep(30 * time.Millisecond)
	shouldPanic = false
	req3 := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req3.RemoteAddr = "10.0.0.7:1234"
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusInternalServerError {
		t.Fatalf("expected new probe to reach proxy and return 500, got %d", rec3.Code)
	}
}
