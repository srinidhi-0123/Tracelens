package main

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"tracelens/internal/metrics"
	"tracelens/internal/ratelimiter"
)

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
	handler := newProxyHandler(proxy, limiter, m)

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
	handler := newProxyHandler(proxy, limiter, m)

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
	handler := newProxyHandler(proxy, limiter, m)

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
	handler := newProxyHandler(proxy, limiter, m)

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
	handler := newProxyHandler(proxy, limiter, m)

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
