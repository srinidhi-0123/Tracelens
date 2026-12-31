package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"

	"tracelens/internal/circuitbreaker"
	"tracelens/internal/metrics"
	"tracelens/internal/ratelimiter"
)

// newBenchmarkBackend starts a minimal local mock backend for benchmarking.
func newBenchmarkBackend(b *testing.B) *httptest.Server {
	b.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "OK")
	}))
}

// setupProxyBenchmark creates a local backend, a TraceLens server, and the
// proxy's custom transport so callers can close its idle connections on teardown.
func setupProxyBenchmark(b *testing.B) (*httptest.Server, *httptest.Server, *http.Transport) {
	b.Helper()

	backend := newBenchmarkBackend(b)

	target, err := url.Parse(backend.URL)
	if err != nil {
		backend.Close()
		b.Fatal(err)
	}

	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 100,
		MaxConnsPerHost:     100,
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport

	// Use a very high limit so rate limiting doesn't affect the benchmark.
	limiter := ratelimiter.NewLimiter(1_000_000_000, 1_000_000_000)

	metricsEngine, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		backend.Close()
		b.Fatal(err)
	}

	breaker, err := circuitbreaker.New(
		circuitbreaker.DefaultFailureThreshold,
		circuitbreaker.DefaultOpenTimeout,
	)
	if err != nil {
		backend.Close()
		b.Fatal(err)
	}

	mux := newServerMux(proxy, limiter, metricsEngine, breaker, "dashboard")
	tracelens := httptest.NewServer(mux)

	return backend, tracelens, transport
}

func newBenchmarkClient() *http.Client {
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 100,
		MaxConnsPerHost:     100,
	}

	return &http.Client{
		Transport: transport,
	}
}

// Measures requests sent directly to the backend.
func BenchmarkDirectBackend(b *testing.B) {
	backend := newBenchmarkBackend(b)
	defer backend.Close()

	client := newBenchmarkClient()
	defer client.CloseIdleConnections()
	url := backend.URL + "/bench"

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		resp, err := client.Get(url)
		if err != nil {
			b.Fatal(err)
		}

		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			b.Fatalf("expected HTTP 200 OK, got %d", resp.StatusCode)
		}
	}
}

// Measures concurrent requests sent directly to the backend.
func BenchmarkDirectBackendParallel(b *testing.B) {
	backend := newBenchmarkBackend(b)
	defer backend.Close()

	client := newBenchmarkClient()
	defer client.CloseIdleConnections()
	url := backend.URL + "/bench"

	var errOnce sync.Once
	var firstErr error
	recordErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
		})
	}

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := client.Get(url)
			if err != nil {
				recordErr(err)
				return
			}

			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				recordErr(fmt.Errorf("expected HTTP 200 OK, got %d", resp.StatusCode))
			}
		}
	})

	if firstErr != nil {
		b.Fatal(firstErr)
	}
}

// Measures requests sent through TraceLens to the backend.
func BenchmarkThroughTraceLens(b *testing.B) {
	backend, tracelens, proxyTransport := setupProxyBenchmark(b)
	defer backend.Close()
	defer proxyTransport.CloseIdleConnections()
	defer tracelens.Close()

	client := newBenchmarkClient()
	defer client.CloseIdleConnections()
	url := tracelens.URL + "/bench"

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		resp, err := client.Get(url)
		if err != nil {
			b.Fatal(err)
		}

		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			b.Fatalf("expected HTTP 200 OK, got %d", resp.StatusCode)
		}
	}
}

// Measures concurrent requests through TraceLens.
func BenchmarkThroughTraceLensParallel(b *testing.B) {
	backend, tracelens, proxyTransport := setupProxyBenchmark(b)
	defer backend.Close()
	defer proxyTransport.CloseIdleConnections()
	defer tracelens.Close()

	client := newBenchmarkClient()
	defer client.CloseIdleConnections()
	url := tracelens.URL + "/bench"

	var errOnce sync.Once
	var firstErr error
	recordErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
		})
	}

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := client.Get(url)
			if err != nil {
				recordErr(err)
				return
			}

			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				recordErr(fmt.Errorf("expected HTTP 200 OK, got %d", resp.StatusCode))
			}
		}
	})

	if firstErr != nil {
		b.Fatal(firstErr)
	}
}
