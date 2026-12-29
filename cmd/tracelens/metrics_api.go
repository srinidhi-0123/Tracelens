package main

import (
	"encoding/json"
	"log"
	"net/http"
	"time"
	"tracelens/internal/metrics"
)

type metricsResponse struct {
	TotalRequests int64         `json:"total_requests"`
	StatusCounts  map[int]int64 `json:"status_counts"`
	SampleCount   int           `json:"sample_count"`
	P50Ms         float64       `json:"p50_ms"`
	P95Ms         float64       `json:"p95_ms"`
	P99Ms         float64       `json:"p99_ms"`
}

func durationToMs(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func newMetricsHandler(m *metrics.Metrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		snap := m.Snapshot()
		resp := metricsResponse{
			TotalRequests: snap.TotalRequests,
			StatusCounts:  snap.StatusCounts,
			SampleCount:   snap.SampleCount,
			P50Ms:         durationToMs(snap.P50),
			P95Ms:         durationToMs(snap.P95),
			P99Ms:         durationToMs(snap.P99),
		}

		// Marshal before writing headers so encoding errors can still return 500.
		payload, err := json.Marshal(resp)
		if err != nil {
			log.Printf("failed to encode metrics response: %v", err)
			http.Error(w, "Failed to encode metrics", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(payload); err != nil {
			log.Printf("failed to write metrics response: %v", err)
		}
	})
}

type bottleneckResponse struct {
	Endpoint      string  `json:"endpoint"`
	TotalRequests int64   `json:"total_requests"`
	SampleCount   int     `json:"sample_count"`
	P50Ms         float64 `json:"p50_ms"`
	P95Ms         float64 `json:"p95_ms"`
	P99Ms         float64 `json:"p99_ms"`
	IsBottleneck  bool    `json:"is_bottleneck"`
}

func newBottlenecksHandler(m *metrics.Metrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		statuses, err := m.DetectBottlenecks(metrics.DefaultBottleneckThreshold, metrics.DefaultMinBottleneckSamples)
		if err != nil {
			log.Printf("failed to detect bottlenecks: %v", err)
			http.Error(w, "Failed to detect bottlenecks", http.StatusInternalServerError)
			return
		}

		// Always allocate a non-nil slice so empty results serialize as [] instead of null.
		resp := make([]bottleneckResponse, 0, len(statuses))
		for _, s := range statuses {
			resp = append(resp, bottleneckResponse{
				Endpoint:      s.Endpoint,
				TotalRequests: s.TotalRequests,
				SampleCount:   s.SampleCount,
				P50Ms:         durationToMs(s.P50),
				P95Ms:         durationToMs(s.P95),
				P99Ms:         durationToMs(s.P99),
				IsBottleneck:  s.IsBottleneck,
			})
		}

		payload, err := json.Marshal(resp)
		if err != nil {
			log.Printf("failed to encode bottlenecks response: %v", err)
			http.Error(w, "Failed to encode bottlenecks", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(payload); err != nil {
			log.Printf("failed to write bottlenecks response: %v", err)
		}
	})
}
