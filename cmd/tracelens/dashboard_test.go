package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"tracelens/internal/metrics"
)

func TestDashboardRoutesServeAssets(t *testing.T) {
	mux := http.NewServeMux()
	m, err := metrics.NewMetrics(metricsWindowSize)
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/metrics", newMetricsHandler(m))
	mux.Handle("/bottlenecks", newBottlenecksHandler(m))
	registerDashboardRoutes(mux, "../../dashboard")

	cases := []struct {
		path        string
		wantContain string
	}{
		{"/dashboard", "TRACELENS"},
		{"/dashboard/", "TRACELENS"},
		{"/dashboard/styles.css", "--accent-lime"},
		{"/dashboard/app.js", "POLL_INTERVAL_MS"},
		{"/metrics", `"total_requests":0`},
		{"/bottlenecks", "[]"},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected HTTP 200, got %d", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), tc.wantContain) {
			t.Fatalf("%s: expected body to contain %q", tc.path, tc.wantContain)
		}
	}
}
