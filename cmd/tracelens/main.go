package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
	"tracelens/internal/circuitbreaker"
	"tracelens/internal/metrics"
	"tracelens/internal/ratelimiter"
)

const (
	metricsWindowSize   = 1000
	bottleneckThreshold = metrics.DefaultBottleneckThreshold
)

// statusRecorder wraps http.ResponseWriter to capture and forward only the
// first HTTP status code written for a request.
type statusRecorder struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
}

func newStatusRecorder(w http.ResponseWriter) *statusRecorder {
	return &statusRecorder{
		ResponseWriter: w,
		statusCode:     http.StatusOK,
	}
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.statusCode = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController access the underlying ResponseWriter.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func newProxyHandler(proxy http.Handler, limiter *ratelimiter.Limiter, m *metrics.Metrics, cb *circuitbreaker.CircuitBreaker) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := newStatusRecorder(w)
		defer func() {
			m.RecordEndpoint(r.URL.Path, recorder.statusCode, time.Since(start))
		}()

		// Extract client IP address
		clientIP, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(recorder, "Invalid client address", http.StatusBadRequest)
			return
		}

		// Check rate limit
		if !limiter.Allow(clientIP) {
			http.Error(recorder, "Rate limit exceeded", http.StatusTooManyRequests)
			return
		}

		// Check circuit breaker before calling the upstream proxy.
		allowed, token := cb.Allow()
		if !allowed {
			http.Error(recorder, "Service temporarily unavailable", http.StatusServiceUnavailable)
			return
		}

		// Always release the breaker outcome (including any HALF-OPEN probe
		// slot) even if proxy.ServeHTTP panics.
		recorded := false
		defer func() {
			if !recorded {
				cb.RecordFailure(token)
			}
		}()

		fmt.Println("Incoming request from:", clientIP)
		fmt.Println("Incoming request headers:")
		fmt.Println(r.Header)

		// Forward allowed requests to backend
		proxy.ServeHTTP(recorder, r)
		recorded = true

		if recorder.statusCode >= http.StatusInternalServerError {
			cb.RecordFailure(token)
		} else {
			cb.RecordSuccess(token)
		}
	})
}

func newServerMux(proxy http.Handler, limiter *ratelimiter.Limiter, metricsEngine *metrics.Metrics, breaker *circuitbreaker.CircuitBreaker, dashboardDir string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/metrics", newMetricsHandler(metricsEngine))
	mux.Handle("/bottlenecks", newBottlenecksHandler(metricsEngine))
	registerDashboardRoutes(mux, dashboardDir)
	mux.Handle("/", newProxyHandler(proxy, limiter, metricsEngine, breaker))
	return mux
}

func main() {
	backendURL, err := url.Parse("http://localhost:9000")
	if err != nil {
		log.Fatal(err)
	}

	transport := &http.Transport{
		ResponseHeaderTimeout: 2 * time.Second,
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	proxy.Transport = transport

	limiter := ratelimiter.NewLimiter(5, 1)

	metricsEngine, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		log.Fatal(err)
	}

	breaker, err := circuitbreaker.New(circuitbreaker.DefaultFailureThreshold, circuitbreaker.DefaultOpenTimeout)
	if err != nil {
		log.Fatal(err)
	}

	mux := newServerMux(proxy, limiter, metricsEngine, breaker, "dashboard")
	fmt.Println("TraceLens server starting on port 8080...")

	err = http.ListenAndServe(":8080", mux)
	if err != nil {
		log.Fatal(err)
	}
}
