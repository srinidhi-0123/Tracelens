package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"tracelens/internal/metrics"
)

func TestMetricsHandlerEmpty(t *testing.T) {
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newMetricsHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", ct)
	}

	var got metricsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("failed to decode JSON: %v", err)
	}
	if got.TotalRequests != 0 {
		t.Fatalf("expected total_requests=0, got %d", got.TotalRequests)
	}
	if got.StatusCounts == nil || len(got.StatusCounts) != 0 {
		t.Fatalf("expected empty non-nil status_counts, got %#v", got.StatusCounts)
	}
	if got.SampleCount != 0 {
		t.Fatalf("expected sample_count=0, got %d", got.SampleCount)
	}
	if got.P50Ms != 0 || got.P95Ms != 0 || got.P99Ms != 0 {
		t.Fatalf("expected zero latencies, got p50=%v p95=%v p99=%v", got.P50Ms, got.P95Ms, got.P99Ms)
	}
}

func TestMetricsHandlerSuccess(t *testing.T) {
	m, err := metrics.NewMetrics(100)
	if err != nil {
		t.Fatal(err)
	}

	// Record 100 samples (1ms..100ms) with mixed status codes.
	for i := 1; i <= 98; i++ {
		m.Record(http.StatusOK, time.Duration(i)*time.Millisecond)
	}
	m.Record(http.StatusTooManyRequests, 99*time.Millisecond)
	m.Record(http.StatusBadGateway, 100*time.Millisecond)

	handler := newMetricsHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", ct)
	}

	var got metricsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("failed to decode JSON: %v", err)
	}
	if got.TotalRequests != 100 {
		t.Fatalf("expected total_requests=100, got %d", got.TotalRequests)
	}
	if got.SampleCount != 100 {
		t.Fatalf("expected sample_count=100, got %d", got.SampleCount)
	}
	if got.StatusCounts[http.StatusOK] != 98 ||
		got.StatusCounts[http.StatusTooManyRequests] != 1 ||
		got.StatusCounts[http.StatusBadGateway] != 1 ||
		len(got.StatusCounts) != 3 {
		t.Fatalf("unexpected status_counts: %v", got.StatusCounts)
	}
	if got.P50Ms != 50 || got.P95Ms != 95 || got.P99Ms != 99 {
		t.Fatalf("expected p50=50 p95=95 p99=99 ms, got p50=%v p95=%v p99=%v", got.P50Ms, got.P95Ms, got.P99Ms)
	}
}

func TestMetricsHandlerMethodNotAllowed(t *testing.T) {
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newMetricsHandler(m)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/metrics", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: expected HTTP 405, got %d", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("%s: expected Allow header %q, got %q", method, http.MethodGet, allow)
		}
	}
}

func TestBottlenecksHandlerEmpty(t *testing.T) {
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newBottlenecksHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/bottlenecks", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", ct)
	}
	if body := rec.Body.String(); body != "[]" {
		t.Fatalf("expected empty JSON array [], got %q", body)
	}

	var got []bottleneckResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("failed to decode JSON: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 entries, got %d", len(got))
	}
}

func TestBottlenecksHandlerHealthyEndpoint(t *testing.T) {
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < metrics.DefaultMinBottleneckSamples; i++ {
		m.RecordEndpoint("/healthy", http.StatusOK, 100*time.Millisecond)
	}

	handler := newBottlenecksHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/bottlenecks", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", ct)
	}

	var got []bottleneckResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("failed to decode JSON: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 endpoint, got %d (%+v)", len(got), got)
	}
	ep := got[0]
	if ep.Endpoint != "/healthy" ||
		ep.TotalRequests != 20 ||
		ep.SampleCount != 20 ||
		ep.P50Ms != 100 ||
		ep.P95Ms != 100 ||
		ep.P99Ms != 100 ||
		ep.IsBottleneck {
		t.Fatalf("unexpected healthy endpoint response: %+v", ep)
	}
}

func TestBottlenecksHandlerBottleneckEndpoint(t *testing.T) {
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 18; i++ {
		m.RecordEndpoint("/slow", http.StatusOK, 100*time.Millisecond)
	}
	m.RecordEndpoint("/slow", http.StatusOK, 600*time.Millisecond)
	m.RecordEndpoint("/slow", http.StatusOK, 700*time.Millisecond)

	handler := newBottlenecksHandler(m)

	req := httptest.NewRequest(http.MethodGet, "/bottlenecks", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", ct)
	}

	var got []bottleneckResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("failed to decode JSON: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 endpoint, got %d (%+v)", len(got), got)
	}
	ep := got[0]
	if ep.Endpoint != "/slow" ||
		ep.TotalRequests != 20 ||
		ep.SampleCount != 20 ||
		ep.P50Ms != 100 ||
		ep.P95Ms != 600 ||
		ep.P99Ms != 700 ||
		!ep.IsBottleneck {
		t.Fatalf("unexpected bottleneck endpoint response: %+v", ep)
	}
}

func TestBottlenecksHandlerMethodNotAllowed(t *testing.T) {
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	handler := newBottlenecksHandler(m)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/bottlenecks", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: expected HTTP 405, got %d", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("%s: expected Allow header %q, got %q", method, http.MethodGet, allow)
		}
	}
}
