# TraceLens

TraceLens is a zero-dependency Go HTTP reverse proxy with built-in traffic protection, rolling latency telemetry, per-endpoint bottleneck detection, and a live monitoring dashboard.

Built purely with the Go standard library (`net/http`, `net/http/httputil`, `sync`, `encoding/json`) and vanilla HTML/CSS/JavaScript, TraceLens is designed to be small, readable, and easy to inspect end to end—without external runtime dependencies or frontend build steps.

> **Status:** MVP / learning and portfolio project. TraceLens is not hardened for production deployment; see [Current Limitations](#current-limitations) for details.

---

## Problem Statement & Motivation

A basic reverse proxy forwards requests blindly:

- A single noisy client can saturate an upstream service.
- When an upstream starts timing out or returning `5xx` errors, continued forwarding amplifies failures instead of failing fast.
- Without per-endpoint percentile latency tracking, slow routes hide behind healthy averages.

TraceLens solves these problems in a single Go binary by composing three concurrency-safe primitives—a per-client token-bucket rate limiter, a bounded rolling-window metrics engine with bottleneck detection, and a three-state circuit breaker—directly around `httputil.ReverseProxy`, paired with JSON telemetry APIs and a live browser dashboard.

---

## Key Features (Implemented)

- **HTTP Reverse Proxy** (`cmd/tracelens/main.go`): Forwards traffic to an upstream HTTP backend (`http://localhost:9000` by default) using `httputil.NewSingleHostReverseProxy` with a `2s` `ResponseHeaderTimeout`. A custom `statusRecorder` wraps `http.ResponseWriter` to capture and forward only the first status code (defaulting to `200 OK` on implicit `Write`).
- **Per-Client Token Bucket Rate Limiting** (`internal/ratelimiter/`): Maintains an independent thread-safe `TokenBucket` for each client IP extracted via `net.SplitHostPort(r.RemoteAddr)`. Defaults in `main.go`: capacity `5` tokens, refill rate `1` token/second. Rejected requests return `429 Too Many Requests`.
- **Rolling Latency Metrics (`p50`, `p95`, `p99`)** (`internal/metrics/metrics.go`): Tracks total requests, per-status-code counts, and a bounded circular buffer of the most recent `1,000` latencies (`sync.RWMutex`). `Snapshot()` copies valid samples chronologically under a read lock, releases the lock before calling `slices.Sort`, and computes nearest-rank percentiles using integer ceiling arithmetic `(p*n + 99) / 100`.
- **Per-Endpoint Bottleneck Detection** (`internal/metrics/bottleneck.go`): Tracks bounded rolling latency windows separately per normalized endpoint path (purely ASCII-numeric segments become `:id`, e.g., `/users/101` → `/users/:id`), capped at `100` tracked endpoints to bound memory. Flags an endpoint as a bottleneck when `sample_count >= 20` and `p95 > 500ms`.
- **Three-State Circuit Breaker** (`internal/circuitbreaker/breaker.go`): Protects the upstream with `CLOSED`, `OPEN`, and `HALF-OPEN` states (defaults: `5` consecutive upstream failures to open, `10s` open timeout, single atomic probe in `HALF-OPEN`). Each `Allow()` call issues a unique single-use token bound to the current state `generation` (cleared on transitions), preventing duplicate outcome updates and stale in-flight responses from corrupting newer states. Upstream `5xx` responses and transport errors count as failures; upstream `4xx` (along with `2xx`/`3xx`) responses count as successful backend responses because the upstream responded; locally generated `400` and `429` responses return before the breaker check and do not update breaker state.
- **Live Monitoring Dashboard** (`dashboard/`): Zero-framework dark control-room UI served at `/dashboard` that polls `GET /metrics` and `GET /bottlenecks` every `2000ms` with non-overlapping request guards, `AbortController` cleanup, safe `textContent` DOM rendering, status-code aggregation (`2xx`/`3xx`/`4xx`/`5xx`, `429`), bottleneck highlighting, and explicit offline/error/empty states. No percentile or bottleneck math is duplicated in JavaScript.

---

## Architecture Overview

TraceLens mounts all routes on a single `http.ServeMux` (`newServerMux` in `cmd/tracelens/main.go`). Telemetry and dashboard routes bypass the proxy middleware stack so operators can still inspect metrics and bottleneck state even when a client is rate-limited or the circuit breaker is `OPEN`.

```mermaid
flowchart LR
    Client["HTTP Client"] --> Mux["http.ServeMux (:8080)"]
    Browser["Browser"] --> Mux

    subgraph Control["Observability & UI Routes (bypass proxy stack)"]
        MetricsAPI["GET /metrics"]
        BottleneckAPI["GET /bottlenecks"]
        Dashboard["GET /dashboard & static assets"]
    end

    Mux --> MetricsAPI
    Mux --> BottleneckAPI
    Mux --> Dashboard

    subgraph Proxy["Proxy Request Pipeline (all other paths)"]
        direction LR
        ProxyHandler["newProxyHandler + statusRecorder"] --> Limiter["Token Bucket Limiter (per IP)"]
        Limiter -->|"Allowed"| Breaker["Circuit Breaker (global)"]
        Breaker -->|"Allowed"| ReverseProxy["ReverseProxy (2s header timeout)"]
        ReverseProxy --> Backend["Upstream Backend (:9000)"]
    end

    Mux -->|"/*"| ProxyHandler

    ProxyHandler -.->|"defer RecordEndpoint"| Metrics["Metrics Engine (1000-sample ring buffer)"]
    MetricsAPI -->|"Snapshot()"| Metrics
    BottleneckAPI -->|"DetectBottlenecks()"| Metrics
    Browser -.->|"Poll every 2s"| MetricsAPI
    Browser -.->|"Poll every 2s"| BottleneckAPI
```

---

## Request Lifecycle

Every request matching `/` passes through `newProxyHandler` (`cmd/tracelens/main.go`) in the following order:

1. **Start timer & wrap writer**: Captures `start := time.Now()` and wraps `w` in `newStatusRecorder(w)` (initial `statusCode: http.StatusOK`).
2. **Guarantee single metric record**: Registers `defer m.RecordEndpoint(r.URL.Path, recorder.statusCode, time.Since(start))` so every exit path—including `400`, `429`, `503`, `502`, and normal upstream responses—is recorded exactly once into both global metrics and the normalized endpoint bucket.
3. **Extract client IP**: Calls `net.SplitHostPort(r.RemoteAddr)`. If invalid, writes `400 Bad Request` through `recorder` and returns without touching the rate limiter or circuit breaker.
4. **Rate-limit check**: Calls `limiter.Allow(clientIP)`. If exhausted, writes `429 Too Many Requests` through `recorder` and returns without touching the circuit breaker.
5. **Circuit-breaker admission**: Calls `allowed, token := cb.Allow()`. If `OPEN` (or a `HALF-OPEN` probe is already in flight), writes `503 Service Unavailable` through `recorder` and returns immediately without contacting the upstream.
6. **Panic-safe outcome guard**: Registers a deferred fallback that calls `cb.RecordFailure(token)` if `proxy.ServeHTTP` panics before `recorded` is set to `true`, ensuring a `HALF-OPEN` probe slot can never remain stuck.
7. **Forward to upstream**: Calls `proxy.ServeHTTP(recorder, r)` and marks `recorded = true`. Transport errors and `ResponseHeaderTimeout` (`2s`) expirations are handled by `httputil.ReverseProxy`'s default error handler, which writes `502 Bad Gateway` through `recorder`.
8. **Report outcome to breaker**: Calls `cb.RecordFailure(token)` if `recorder.statusCode >= 500`, otherwise `cb.RecordSuccess(token)` (including upstream `4xx`, which confirms the backend responded).
9. **Record metrics**: Outer `defer` executes and records the final captured status code and request duration.

---

## Technology Stack

- **Language & Runtime**: Go `1.27.5` (`go.mod`)
- **Backend Libraries**: Go standard library only (zero third-party dependencies)
- **Frontend**: Plain HTML5, CSS3 (CSS custom properties, CSS Grid, tabular monospace numerals), and ES6+ JavaScript (`fetch`, `Promise.all`, `AbortController`)
- **Testing & Benchmarking**: Go `testing` (`testing.T`, `testing.B`) and `net/http/httptest`

---

## Project Directory Structure

```text
tracelens/
├── go.mod                                  # module tracelens, go 1.27.5
├── README.md                               # Project documentation
├── cmd/
│   ├── backend/
│   │   └── main.go                         # Mock HTTP backend (:9000) with /hello and /slow (5s)
│   └── tracelens/
│       ├── main.go                         # Reverse proxy, statusRecorder, newServerMux (:8080)
│       ├── metrics_api.go                  # GET /metrics and GET /bottlenecks JSON handlers
│       ├── dashboard.go                    # Static routes for /dashboard and /dashboard/
│       ├── main_test.go                    # statusRecorder & proxy handler tests (9 tests)
│       ├── metrics_api_test.go             # API handler tests (7 tests)
│       ├── dashboard_test.go               # Dashboard route & asset tests (1 test)
│       ├── integration_test.go             # End-to-end httptest integration tests (6 tests)
│       └── proxy_bench_test.go             # Direct vs. TraceLens proxy benchmarks (4 benchmarks)
├── dashboard/
│   ├── index.html                          # Control-room dashboard markup
│   ├── styles.css                          # Deep graphite / lime / amber / muted-red theme
│   └── app.js                              # 2s live polling client
└── internal/
    ├── ratelimiter/
    │   ├── token_bucket.go                 # Thread-safe TokenBucket implementation
    │   ├── token_bucket_test.go            # TokenBucket unit tests (4 tests)
    │   ├── limiter.go                      # Per-client Limiter map wrapper
    │   ├── limiter_test.go                 # Multi-client isolation test (1 test)
    │   └── limiter_bench_test.go           # Rate-limiter benchmarks (4 benchmarks)
    ├── metrics/
    │   ├── metrics.go                      # Rolling-window Metrics & Snapshot percentiles
    │   ├── metrics_test.go                 # Metrics unit tests (8 tests)
    │   ├── bottleneck.go                   # Path normalization & DetectBottlenecks
    │   ├── bottleneck_test.go              # Bottleneck & normalization tests (8 tests)
    │   └── metrics_bench_test.go           # Metrics & bottleneck benchmarks (6 benchmarks)
    └── circuitbreaker/
        ├── breaker.go                      # 3-state CircuitBreaker with single-use tokens
        ├── breaker_test.go                 # State, stale-token, duplicate & concurrency tests (9 tests)
        └── breaker_bench_test.go           # Circuit-breaker benchmarks (5 benchmarks)
```

---

## Prerequisites & Setup

### Prerequisites
- Go `1.27.5` (or compatible Go toolchain)
- No `go get`, package installation, or frontend build step is required.

### Run Locally

1. **Start the mock backend** (Terminal 1, from repository root):
   ```sh
   go run ./cmd/backend
   ```
   Starts on `:9000` with two routes:
   - `/hello` — returns plain text immediately (`200 OK`)
   - `/slow` — sleeps `5s` before responding (triggers TraceLens's `2s` `ResponseHeaderTimeout` → `502 Bad Gateway`)

2. **Start TraceLens** (Terminal 2, from repository root so `dashboard/` resolves):
   ```sh
   go run ./cmd/tracelens
   ```
   Starts on `:8080`.

3. **Open the live dashboard**:
   ```text
   http://localhost:8080/dashboard
   ```

4. **Send sample traffic and inspect APIs**:
   ```sh
   curl http://localhost:8080/hello
   curl http://localhost:8080/metrics
   curl http://localhost:8080/bottlenecks
   ```

### Build Binaries
```sh
go build ./cmd/backend
go build ./cmd/tracelens
```

### Default Configuration (Hardcoded in Source)

There are currently no CLI flags, environment variables, or config files. Current defaults are:

| Setting | Default Value | Defined In |
|---------|---------------|------------|
| TraceLens listen address | `:8080` | `cmd/tracelens/main.go` |
| Upstream backend URL | `http://localhost:9000` | `cmd/tracelens/main.go` |
| Mock backend listen address | `:9000` | `cmd/backend/main.go` |
| Upstream `ResponseHeaderTimeout` | `2s` | `cmd/tracelens/main.go` |
| Rate limiter capacity / refill | `5` tokens, `1` token/s per IP | `cmd/tracelens/main.go` |
| Metrics rolling window size | `1000` samples | `cmd/tracelens/main.go` |
| Max tracked endpoints | `100` | `internal/metrics/bottleneck.go` |
| Bottleneck threshold (p95) | `500ms` | `internal/metrics/bottleneck.go` |
| Bottleneck min samples | `20` | `internal/metrics/bottleneck.go` |
| Circuit breaker failure threshold | `5` consecutive failures | `internal/circuitbreaker/breaker.go` |
| Circuit breaker open timeout | `10s` | `internal/circuitbreaker/breaker.go` |
| Dashboard poll interval | `2000ms` | `dashboard/app.js` |

---

## API Documentation

### Routes

| Route | Allowed Methods | Purpose |
|-------|-----------------|---------|
| `GET /metrics` | `GET` (`405` + `Allow: GET` otherwise) | Global request count, status distribution, sample count, and p50/p95/p99 latency |
| `GET /bottlenecks` | `GET` (`405` + `Allow: GET` otherwise) | Per-endpoint latency stats and backend-computed bottleneck flag |
| `/dashboard` | `GET`, `HEAD` (`405` + `Allow: GET, HEAD` otherwise) | Serves `dashboard/index.html` (`200 OK`) |
| `/dashboard/*` | `GET`, `HEAD` | Static CSS/JS dashboard assets |
| `/*` | Any | Proxied to upstream backend with rate limit, circuit breaker, and metrics |

Both JSON APIs set `Content-Type: application/json` and marshal the response before writing headers so encoding errors return `500 Internal Server Error`.

### `GET /metrics`

Returns global metrics from `m.Snapshot()`.

```json
{
  "total_requests": 100,
  "status_counts": {
    "200": 98,
    "429": 1,
    "502": 1
  },
  "sample_count": 100,
  "p50_ms": 50,
  "p95_ms": 95,
  "p99_ms": 99
}
```

When no requests have been recorded, `total_requests`, `sample_count`, and latencies are `0`, and `status_counts` is `{}`.

### `GET /bottlenecks`

Returns a JSON array sorted alphabetically by normalized `endpoint`, using `metrics.DefaultBottleneckThreshold` (`500ms`) and `metrics.DefaultMinBottleneckSamples` (`20`). Returns `[]` (never `null`) when no endpoints are tracked.

```json
[
  {
    "endpoint": "/healthy",
    "total_requests": 20,
    "sample_count": 20,
    "p50_ms": 100,
    "p95_ms": 100,
    "p99_ms": 100,
    "is_bottleneck": false
  },
  {
    "endpoint": "/slow",
    "total_requests": 20,
    "sample_count": 20,
    "p50_ms": 100,
    "p95_ms": 600,
    "p99_ms": 700,
    "is_bottleneck": true
  }
]
```

### Proxy Error Status Codes

- `400 Bad Request` — Invalid `r.RemoteAddr` format (not counted by limiter or breaker)
- `429 Too Many Requests` — Client IP rate limit exceeded (not counted by breaker)
- `502 Bad Gateway` — Upstream unavailable or `ResponseHeaderTimeout` exceeded (counts as breaker failure)
- `503 Service Unavailable` — Circuit breaker is `OPEN` or a `HALF-OPEN` probe is already in flight (upstream not called)

---

## Testing

The repository includes **53** test functions across unit, handler, asset, and end-to-end integration tests:

- `internal/ratelimiter` (`5` tests): initial capacity, fake-clock refill, capacity cap, independent client isolation, concurrency.
- `internal/metrics` (`16` tests): validation, empty snapshot, status grouping, ring-buffer wrap-around and chronological copying, nearest-rank percentiles, snapshot map isolation, concurrency, bottleneck threshold/min-sample rules, rolling-window recovery, bounded endpoint cap, and numeric path normalization.
- `internal/circuitbreaker` (`9` tests): validation, threshold/reset, open rejection, `HALF-OPEN` single probe success/failure, stale-token rejection across transitions, duplicate outcome rejection, 100-goroutine single-probe race check, and mixed concurrent stress.
- `cmd/tracelens` (`23` tests): `statusRecorder`, proxy paths (`200`/`400`/`404`/`429`/`500`/`502`/`503`), panic release of `HALF-OPEN` probe, `/metrics` & `/bottlenecks` APIs, `/dashboard` static routes, and 6 end-to-end `httptest.Server` integration tests covering forwarding, rate limiting, upstream timeout/failure, circuit breaking, API scrape isolation, and concurrent bottleneck detection.

Run all tests and static checks:

```sh
go test -count=1 ./...
go vet ./...
```

*(Optionally run `go test -race ./...` on environments with CGO enabled.)*

---

## Benchmarks

### Running Benchmarks

Linux / macOS (bash, zsh):
```sh
go test -bench=. -benchmem -run=^$ ./...
```

Windows PowerShell 5.1 (quote flags with `.` and `^$`):
```powershell
go test "-bench=." -benchmem "-run=^$" ./...
```

To run the end-to-end proxy benchmarks with repeated runs:
```powershell
go test "-bench=." -benchmem -count=3 "-run=^$" ./cmd/tracelens
```

### Methodology & Important Caveats

- All proxy benchmarks (`cmd/tracelens/proxy_bench_test.go`) run **in-process over local loopback** using `httptest.NewServer` for both the mock backend and TraceLens.
- The backend returns a minimal 2-byte `"OK"` response on `/bench`.
- Both the benchmark client and the reverse proxy configure pooled `http.Transport` settings (`MaxIdleConns: 100`, `MaxIdleConnsPerHost: 100`, `MaxConnsPerHost: 100`).
- Rate limiting is raised to `1,000,000,000` capacity / refill per second so successful forwarding is measured rather than `429` rejections.
- `b.ReportAllocs()` measures `B/op` and `allocs/op` across the **entire Go test process** (`runtime.MemStats` delta)—meaning direct-backend numbers include client and backend allocations, and TraceLens numbers include client, proxy, and backend allocations together.
- **These numbers measure relative in-process overhead only—they do not represent production network latency, TLS cost, payload streaming, or real-world throughput.** Note also that production `cmd/tracelens/main.go` leaves `MaxIdleConnsPerHost` at Go's default (`2`) and sets `ResponseHeaderTimeout: 2s`.

### Measured Environment
- **OS / Architecture**: Windows 11, `amd64`
- **CPU**: Intel Core i5-13420H
- **Go**: `1.27.5`

### End-to-End Proxy Benchmark Results

**Parallel benchmarks (`CPU=4`, 3 runs):**

| Benchmark | Run 1 | Run 2 | Run 3 | Allocations |
|-----------|-------|-------|-------|-------------|
| Direct backend | `13,206 ns/op` | `13,384 ns/op` | `13,386 ns/op` | `5,081 B/op`, `62 allocs/op` |
| Through TraceLens | `40,211 ns/op` | `39,435 ns/op` | `39,046 ns/op` | `~44,747 B/op`, `144 allocs/op` |

**Sequential benchmarks (`CPU=12`, 3 runs):**

| Benchmark | Run 1 | Run 2 | Run 3 | Allocations |
|-----------|-------|-------|-------|-------------|
| Direct backend | `61,113 ns/op` | `64,855 ns/op` | `63,746 ns/op` | `~5,138 B/op`, `63 allocs/op` |
| Through TraceLens | `142,379 ns/op` | `142,369 ns/op` | `139,140 ns/op` | `~45,106 B/op`, `146 allocs/op` |

In these loopback runs, routing through TraceLens added roughly `26 µs/op` of median overhead in the `CPU=4` parallel case (`~3.0×` direct) and roughly `79 µs/op` of median overhead in the `CPU=12` sequential case (`~2.2×` direct), including `httputil.ReverseProxy`, `statusRecorder`, rate limiter, circuit breaker, and metrics recording.

### Package Microbenchmarks (Single Run, `windows/amd64`, `-12`)

Measured separately for `internal/ratelimiter` and `internal/metrics` (see `limiter_bench_test.go` and `metrics_bench_test.go` for setup details):

| Benchmark | Time | Memory | Allocs |
|-----------|------|--------|--------|
| `BenchmarkTokenBucketAllow-12` | `23.10 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkLimiterAllow-12` | `45.17 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkLimiterAllowSingleClientParallel-12` | `104.4 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkLimiterAllowManyClientsParallel-12` | `104.9 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkRecord-12` | `39.89 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkRecordEndpointStatic-12` | `165.5 ns/op` | `40 B/op` | `2 allocs/op` |
| `BenchmarkRecordEndpointDynamic-12` | `255.6 ns/op` | `64 B/op` | `2 allocs/op` |
| `BenchmarkSnapshotFullWindow-12` | `25,097 ns/op` | `8,384 B/op` | `3 allocs/op` |
| `BenchmarkDetectBottlenecks-12` | `1,959,839 ns/op` | `847,619 B/op` | `302 allocs/op` |
| `BenchmarkRecordAndSnapshotParallel-12` | `709.9 ns/op` | `524 B/op` | `0 allocs/op`* |

*\*`BenchmarkRecordAndSnapshotParallel` runs 1 `Snapshot()` per 16 iterations (`3 / 16` rounds down to `0` integer `allocs/op`).*

`internal/circuitbreaker/breaker_bench_test.go` contains 5 additional microbenchmarks (`BenchmarkAllowAndRecordSuccess`, `BenchmarkAllowAndRecordFailure`, `BenchmarkAllowRejectedOpen`, `BenchmarkHalfOpenRecoveryCycle`, `BenchmarkCircuitBreakerParallel`). Run them locally with `go test "-bench=." -benchmem "-run=^$" ./internal/circuitbreaker`.

---

## Current Limitations

The following constraints exist in the current implementation:

- **Hardcoded configuration**: Ports, upstream URL, timeouts, rate-limit parameters, rolling window size, bottleneck threshold, and circuit-breaker thresholds are hardcoded in source.
- **In-memory state only**: All metrics, endpoint trackers, rate-limiter buckets, and circuit-breaker state are lost on restart.
- **Single upstream & global circuit breaker**: Forwards to a single backend with one shared breaker (not per-endpoint or multi-upstream).
- **Unbounded rate-limiter client map**: `Limiter.buckets` does not evict inactive client IPs (unlike `Metrics.endpoints`, which is capped at `100`).
- **Simple numeric path normalization**: Replaces only ASCII-digit segments (`0–9`) with `:id`; UUIDs and hex IDs are not normalized.
- **Client IP from `r.RemoteAddr` only**: Does not parse `X-Forwarded-For` or `Forwarded` headers.
- **No TLS, authentication, or graceful shutdown**: Serves plain HTTP with unauthenticated `/metrics`, `/bottlenecks`, and `/dashboard` routes, and no signal-based `Server.Shutdown`.
- **Relative dashboard path**: `cmd/tracelens` expects to be started from the repository root so `"dashboard"` resolves.
- **Observability gaps**: Circuit-breaker state and rate-limiter rejection metrics are not yet exposed as dedicated API fields.
- **Hot-path optimization opportunities**: `normalizeEndpointPath` allocates via `strings.Split`/`strings.Join` even for static paths (`2 allocs/op`); `Snapshot()` copies and sorts the full `1,000`-sample window on every call; `cmd/tracelens/main.go` relies on Go's default `MaxIdleConnsPerHost: 2`.

---

## Future Improvements

These items are **not implemented yet** and represent natural next steps:

- External configuration via flags, environment variables, or config file, plus graceful shutdown on `SIGINT`/`SIGTERM`.
- Explicit production `http.Transport` connection pooling configuration.
- TTL/LRU eviction for idle entries in `ratelimiter.Limiter`.
- Embedding `dashboard/` via `embed.FS` so the binary runs from any working directory.
- Exposing circuit-breaker state and rate-limiter stats via JSON APIs and displaying them in the dashboard (and optional Prometheus format).
- Per-endpoint circuit breakers and multi-upstream load balancing.
- Zero-allocation fast path for static routes in `normalizeEndpointPath` and streaming quantiles (e.g., HDR histogram or t-digest) for larger windows.
- UUID/hex segment detection for dynamic path normalization.
- Optional `X-Forwarded-For` handling with trusted-proxy validation.
