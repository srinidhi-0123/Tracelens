package metrics_test

import (
	"fmt"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"tracelens/internal/metrics"
)

const benchWindowSize = 1000

var (
	benchStatuses = [...]int{
		http.StatusOK,
		http.StatusOK,
		http.StatusOK,
		http.StatusOK,
		http.StatusOK,
		http.StatusCreated,
		http.StatusNotFound,
		http.StatusTooManyRequests,
		http.StatusBadGateway,
	}

	benchSnapshotSink    metrics.Snapshot
	benchBottlenecksSink []metrics.EndpointStatus
)

// makeMixedLatencies returns a deterministic slice of unsorted realistic
// durations spanning fast healthy responses through slow bottleneck latencies.
func makeMixedLatencies(n int) []time.Duration {
	latencies := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		// Prime-modulo scatter ensures Snapshot/DetectBottlenecks must sort.
		ms := ((i * 73) % 950) + 5
		latencies[i] = time.Duration(ms) * time.Millisecond
	}
	return latencies
}

func makeEndpointLatencies(n int, slow bool) []time.Duration {
	latencies := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		if slow && i%10 == 0 {
			latencies[i] = time.Duration(550+((i*37)%400)) * time.Millisecond
		} else {
			latencies[i] = time.Duration(10+((i*29)%180)) * time.Millisecond
		}
	}
	return latencies
}

// BenchmarkRecord measures the steady-state cost of recording status codes and
// latencies into a full global circular buffer (1,000 samples).
func BenchmarkRecord(b *testing.B) {
	m, err := metrics.NewMetrics(benchWindowSize)
	if err != nil {
		b.Fatal(err)
	}
	latencies := makeMixedLatencies(benchWindowSize)
	for i := 0; i < benchWindowSize; i++ {
		m.Record(benchStatuses[i%len(benchStatuses)], latencies[i])
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Record(benchStatuses[i%len(benchStatuses)], latencies[i%len(latencies)])
	}
}

// BenchmarkRecordEndpointStatic measures recording a pre-warmed static endpoint
// (/hello) into both global metrics and its per-endpoint rolling window.
func BenchmarkRecordEndpointStatic(b *testing.B) {
	m, err := metrics.NewMetrics(benchWindowSize)
	if err != nil {
		b.Fatal(err)
	}
	latencies := makeMixedLatencies(benchWindowSize)
	for i := 0; i < benchWindowSize; i++ {
		m.RecordEndpoint("/hello", benchStatuses[i%len(benchStatuses)], latencies[i])
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.RecordEndpoint("/hello", benchStatuses[i%len(benchStatuses)], latencies[i%len(latencies)])
	}
}

// BenchmarkRecordEndpointDynamic measures recording dynamic paths (/users/101..200)
// that normalize to the pre-warmed /users/:id bucket, capturing normalization cost.
func BenchmarkRecordEndpointDynamic(b *testing.B) {
	m, err := metrics.NewMetrics(benchWindowSize)
	if err != nil {
		b.Fatal(err)
	}
	paths := make([]string, 100)
	for i := range paths {
		paths[i] = fmt.Sprintf("/users/%d", 101+i)
	}
	latencies := makeMixedLatencies(benchWindowSize)
	for i := 0; i < benchWindowSize; i++ {
		m.RecordEndpoint(paths[i%len(paths)], benchStatuses[i%len(benchStatuses)], latencies[i])
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.RecordEndpoint(paths[i%len(paths)], benchStatuses[i%len(benchStatuses)], latencies[i%len(latencies)])
	}
}

// BenchmarkSnapshotFullWindow measures cloning status counts, copying 1,000
// unsorted latency samples in chronological order, sorting, and computing p50/p95/p99.
func BenchmarkSnapshotFullWindow(b *testing.B) {
	m, err := metrics.NewMetrics(benchWindowSize)
	if err != nil {
		b.Fatal(err)
	}
	latencies := makeMixedLatencies(benchWindowSize)
	for i := 0; i < benchWindowSize; i++ {
		m.Record(benchStatuses[i%len(benchStatuses)], latencies[i])
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSnapshotSink = m.Snapshot()
	}
}

// BenchmarkDetectBottlenecks measures evaluating all 100 tracked endpoints
// (each with a full 1,000-sample window), including per-endpoint snapshotting and sorting.
func BenchmarkDetectBottlenecks(b *testing.B) {
	m, err := metrics.NewMetrics(benchWindowSize)
	if err != nil {
		b.Fatal(err)
	}
	healthyLatencies := makeEndpointLatencies(benchWindowSize, false)
	slowLatencies := makeEndpointLatencies(benchWindowSize, true)

	for ep := 0; ep < metrics.DefaultMaxEndpoints; ep++ {
		path := fmt.Sprintf("/api/service-%02d", ep)
		latencies := healthyLatencies
		if ep%10 == 0 {
			latencies = slowLatencies
		}
		for i := 0; i < benchWindowSize; i++ {
			m.RecordEndpoint(path, benchStatuses[i%len(benchStatuses)], latencies[i])
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := m.DetectBottlenecks(
			metrics.DefaultBottleneckThreshold,
			metrics.DefaultMinBottleneckSamples,
		)
		if err != nil {
			b.Fatal(err)
		}
		benchBottlenecksSink = res
	}
}

// BenchmarkRecordAndSnapshotParallel measures concurrent RWMutex contention
// under a mixed write-heavy workload (15 Record calls per 1 Snapshot call).
func BenchmarkRecordAndSnapshotParallel(b *testing.B) {
	m, err := metrics.NewMetrics(benchWindowSize)
	if err != nil {
		b.Fatal(err)
	}
	latencies := makeMixedLatencies(benchWindowSize)
	for i := 0; i < benchWindowSize; i++ {
		m.Record(benchStatuses[i%len(benchStatuses)], latencies[i])
	}

	var nextWorker atomic.Int64

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := int(nextWorker.Add(1)-1) * 131
		var localSnap metrics.Snapshot
		for pb.Next() {
			if i&15 == 0 {
				localSnap = m.Snapshot()
			} else {
				m.Record(benchStatuses[i%len(benchStatuses)], latencies[i%len(latencies)])
			}
			i++
		}
		// Keep localSnap live without writing to a shared global per iteration.
		runtime.KeepAlive(localSnap)
	})
}
