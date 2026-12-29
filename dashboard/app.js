(function () {
  "use strict";

  const POLL_INTERVAL_MS = 2000;
  const METRICS_URL = "/metrics";
  const BOTTLENECKS_URL = "/bottlenecks";

  const dom = {
    liveIndicator: document.getElementById("live-indicator"),
    liveLabel: document.getElementById("live-label"),
    lastUpdated: document.getElementById("last-updated"),
    systemStatus: document.getElementById("system-status"),
    refreshBtn: document.getElementById("refresh-btn"),
    errorBanner: document.getElementById("error-banner"),
    errorMessage: document.getElementById("error-message"),

    kpiTotalRequests: document.getElementById("kpi-total-requests"),
    kpiTrackedEndpoints: document.getElementById("kpi-tracked-endpoints"),
    kpiBottlenecks: document.getElementById("kpi-bottlenecks"),
    kpiFailed5xx: document.getElementById("kpi-failed-5xx"),
    kpiRateLimited: document.getElementById("kpi-rate-limited"),
    kpiCellBottlenecks: document.getElementById("kpi-cell-bottlenecks"),
    kpiCell5xx: document.getElementById("kpi-cell-5xx"),
    kpiCell429: document.getElementById("kpi-cell-429"),

    globalP50: document.getElementById("global-p50"),
    globalP95: document.getElementById("global-p95"),
    globalP99: document.getElementById("global-p99"),
    globalSampleCount: document.getElementById("global-sample-count"),

    distTotalLabel: document.getElementById("dist-total-label"),
    statusBar: document.getElementById("status-bar"),
    count2xx: document.getElementById("count-2xx"),
    count3xx: document.getElementById("count-3xx"),
    count4xx: document.getElementById("count-4xx"),
    count5xx: document.getElementById("count-5xx"),
    pct2xx: document.getElementById("pct-2xx"),
    pct3xx: document.getElementById("pct-3xx"),
    pct4xx: document.getElementById("pct-4xx"),
    pct5xx: document.getElementById("pct-5xx"),
    rawCodesList: document.getElementById("raw-codes-list"),

    endpointSummary: document.getElementById("endpoint-summary"),
    endpointTbody: document.getElementById("endpoint-tbody"),

    actState: document.getElementById("act-state"),
    actLastSuccess: document.getElementById("act-last-success"),
    actRtt: document.getElementById("act-rtt"),
    actErrors: document.getElementById("act-errors"),
  };

  let pollTimerId = null;
  let inFlight = false;
  let activeController = null;
  let hasData = false;
  let consecutiveErrors = 0;

  function formatInt(value) {
    return Number(value || 0).toLocaleString("en-US");
  }

  function formatMs(value) {
    const n = Number(value);
    if (!Number.isFinite(n)) {
      return "—";
    }
    if (n === 0) {
      return "0.0";
    }
    return n < 10 ? n.toFixed(2) : n.toFixed(1);
  }

  function formatTimestamp(date) {
    const pad2 = (n) => String(n).padStart(2, "0");
    const pad3 = (n) => String(n).padStart(3, "0");
    return (
      pad2(date.getHours()) +
      ":" +
      pad2(date.getMinutes()) +
      ":" +
      pad2(date.getSeconds()) +
      "." +
      pad3(date.getMilliseconds())
    );
  }

  function formatPercent(part, total) {
    if (!total) {
      return "0.0%";
    }
    return ((part / total) * 100).toFixed(1) + "%";
  }

  function aggregateStatusCounts(statusCounts) {
    const groups = { c2xx: 0, c3xx: 0, c4xx: 0, c5xx: 0, c429: 0, total: 0 };
    const entries = [];

    if (!statusCounts || typeof statusCounts !== "object") {
      return { groups, entries };
    }

    for (const [rawCode, rawCount] of Object.entries(statusCounts)) {
      const code = Number(rawCode);
      const count = Number(rawCount) || 0;
      if (!Number.isFinite(code) || count <= 0) {
        continue;
      }
      entries.push([code, count]);
      groups.total += count;
      if (code === 429) {
        groups.c429 += count;
      }
      if (code >= 200 && code < 300) {
        groups.c2xx += count;
      } else if (code >= 300 && code < 400) {
        groups.c3xx += count;
      } else if (code >= 400 && code < 500) {
        groups.c4xx += count;
      } else if (code >= 500 && code < 600) {
        groups.c5xx += count;
      }
    }

    entries.sort((a, b) => a[0] - b[0]);
    return { groups, entries };
  }

  function setStatusTag(label, className) {
    dom.systemStatus.textContent = label;
    dom.systemStatus.className = "status-tag " + className;
  }

  function setCellTone(el, tone) {
    el.classList.remove("is-critical", "is-warning", "is-healthy");
    if (tone) {
      el.classList.add(tone);
    }
  }

  function renderDistribution(groups, entries) {
    dom.distTotalLabel.textContent = "TOTAL: " + formatInt(groups.total);

    dom.count2xx.textContent = formatInt(groups.c2xx);
    dom.count3xx.textContent = formatInt(groups.c3xx);
    dom.count4xx.textContent = formatInt(groups.c4xx);
    dom.count5xx.textContent = formatInt(groups.c5xx);

    dom.pct2xx.textContent = formatPercent(groups.c2xx, groups.total);
    dom.pct3xx.textContent = formatPercent(groups.c3xx, groups.total);
    dom.pct4xx.textContent = formatPercent(groups.c4xx, groups.total);
    dom.pct5xx.textContent = formatPercent(groups.c5xx, groups.total);

    dom.statusBar.replaceChildren();
    if (groups.total === 0) {
      const empty = document.createElement("div");
      empty.className = "bar-empty mono";
      empty.textContent = "NO RESPONSE DATA";
      dom.statusBar.appendChild(empty);
    } else {
      const segments = [
        { count: groups.c2xx, cls: "bar-2xx", label: "2xx" },
        { count: groups.c3xx, cls: "bar-3xx", label: "3xx" },
        { count: groups.c4xx, cls: "bar-4xx", label: "4xx" },
        { count: groups.c5xx, cls: "bar-5xx", label: "5xx" },
      ];
      for (const seg of segments) {
        if (seg.count <= 0) {
          continue;
        }
        const div = document.createElement("div");
        div.className = "bar-seg " + seg.cls;
        div.style.width = ((seg.count / groups.total) * 100).toFixed(2) + "%";
        div.title = seg.label + ": " + formatInt(seg.count) + " (" + formatPercent(seg.count, groups.total) + ")";
        dom.statusBar.appendChild(div);
      }
    }

    if (entries.length === 0) {
      dom.rawCodesList.textContent = "—";
    } else {
      dom.rawCodesList.textContent = entries.map(([code, count]) => code + ": " + formatInt(count)).join("  ·  ");
    }
  }

  function renderEndpoints(endpoints) {
    dom.endpointTbody.replaceChildren();

    const bottleneckCount = endpoints.reduce((acc, ep) => acc + (ep.is_bottleneck ? 1 : 0), 0);
    dom.endpointSummary.textContent =
      formatInt(endpoints.length) + " TRACKED · " + formatInt(bottleneckCount) + " BOTTLENECK";

    if (endpoints.length === 0) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 7;
      td.className = "table-state mono";
      td.textContent = "No endpoints tracked yet. Traffic routed through TraceLens will appear here.";
      tr.appendChild(td);
      dom.endpointTbody.appendChild(tr);
      return bottleneckCount;
    }

    // Surface flagged bottlenecks first, then sort alphabetically by endpoint path.
    const sorted = endpoints.slice().sort((a, b) => {
      if (Boolean(a.is_bottleneck) !== Boolean(b.is_bottleneck)) {
        return a.is_bottleneck ? -1 : 1;
      }
      return String(a.endpoint).localeCompare(String(b.endpoint));
    });

    for (const ep of sorted) {
      const tr = document.createElement("tr");
      tr.className = ep.is_bottleneck ? "row-bottleneck" : "row-healthy";

      const tdPath = document.createElement("td");
      tdPath.className = "col-path mono";
      tdPath.textContent = ep.endpoint;
      tr.appendChild(tdPath);

      const tdReq = document.createElement("td");
      tdReq.className = "col-num mono";
      tdReq.textContent = formatInt(ep.total_requests);
      tr.appendChild(tdReq);

      const tdSamples = document.createElement("td");
      tdSamples.className = "col-num mono";
      tdSamples.textContent = formatInt(ep.sample_count);
      tr.appendChild(tdSamples);

      const tdP50 = document.createElement("td");
      tdP50.className = "col-num mono";
      tdP50.textContent = formatMs(ep.p50_ms);
      tr.appendChild(tdP50);

      const tdP95 = document.createElement("td");
      tdP95.className = "col-num mono cell-p95";
      tdP95.textContent = formatMs(ep.p95_ms);
      tr.appendChild(tdP95);

      const tdP99 = document.createElement("td");
      tdP99.className = "col-num mono";
      tdP99.textContent = formatMs(ep.p99_ms);
      tr.appendChild(tdP99);

      const tdStatus = document.createElement("td");
      tdStatus.className = "col-status";
      const badge = document.createElement("span");
      badge.className = ep.is_bottleneck ? "ep-badge ep-badge-bottleneck" : "ep-badge ep-badge-ok";
      badge.textContent = ep.is_bottleneck ? "BOTTLENECK" : "OK";
      tdStatus.appendChild(badge);
      tr.appendChild(tdStatus);

      dom.endpointTbody.appendChild(tr);
    }

    return bottleneckCount;
  }

  function renderSnapshot(metrics, endpoints, now, rttMs) {
    const { groups, entries } = aggregateStatusCounts(metrics.status_counts);
    const bottleneckCount = renderEndpoints(endpoints);

    dom.kpiTotalRequests.textContent = formatInt(metrics.total_requests);
    dom.kpiTrackedEndpoints.textContent = formatInt(endpoints.length);
    dom.kpiBottlenecks.textContent = formatInt(bottleneckCount);
    dom.kpiFailed5xx.textContent = formatInt(groups.c5xx);
    dom.kpiRateLimited.textContent = formatInt(groups.c429);

    setCellTone(dom.kpiCellBottlenecks, bottleneckCount > 0 ? "is-critical" : endpoints.length > 0 ? "is-healthy" : "");
    setCellTone(dom.kpiCell5xx, groups.c5xx > 0 ? "is-critical" : "");
    setCellTone(dom.kpiCell429, groups.c429 > 0 ? "is-warning" : "");

    dom.globalP50.textContent = formatMs(metrics.p50_ms);
    dom.globalP95.textContent = formatMs(metrics.p95_ms);
    dom.globalP99.textContent = formatMs(metrics.p99_ms);
    dom.globalSampleCount.textContent = "SAMPLES: " + formatInt(metrics.sample_count);

    renderDistribution(groups, entries);

    const ts = formatTimestamp(now);
    dom.lastUpdated.textContent = ts;
    dom.actLastSuccess.textContent = ts;
    dom.actRtt.textContent = rttMs.toFixed(1) + " ms";
    dom.actErrors.textContent = "0";
    dom.actState.textContent = "CONNECTED";
    dom.actState.className = "mono activity-val is-live";

    dom.liveIndicator.className = "live-indicator is-live";
    dom.liveLabel.textContent = "LIVE";

    if (bottleneckCount > 0) {
      setStatusTag("DEGRADED", "status-degraded");
    } else {
      setStatusTag("NOMINAL", "status-nominal");
    }

    dom.errorBanner.hidden = true;
    hasData = true;
  }

  function renderError(err) {
    consecutiveErrors += 1;

    dom.liveIndicator.className = "live-indicator is-offline";
    dom.liveLabel.textContent = "OFFLINE";
    setStatusTag("API OFFLINE", "status-offline");

    dom.actState.textContent = "DISCONNECTED";
    dom.actState.className = "mono activity-val is-error";
    dom.actErrors.textContent = formatInt(consecutiveErrors);
    dom.actRtt.textContent = "—";

    const detail = err && err.message ? err.message : "Network error";
    dom.errorMessage.textContent = hasData
      ? detail + " — displaying last successful snapshot; retrying every 2s."
      : detail + " — no telemetry received yet; retrying every 2s.";
    dom.errorBanner.hidden = false;

    if (!hasData) {
      dom.endpointSummary.textContent = "UNAVAILABLE";
      dom.endpointTbody.replaceChildren();
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 7;
      td.className = "table-state mono is-error";
      td.textContent = "Unable to load endpoint telemetry from GET /bottlenecks.";
      tr.appendChild(td);
      dom.endpointTbody.appendChild(tr);
    }
  }

  async function fetchJSON(url, signal) {
    const res = await fetch(url, { cache: "no-store", signal });
    if (!res.ok) {
      throw new Error(url + " returned HTTP " + res.status);
    }
    return res.json();
  }

  async function refresh() {
    if (inFlight) {
      return;
    }

    inFlight = true;
    dom.refreshBtn.disabled = true;
    const controller = new AbortController();
    activeController = controller;
    const started = performance.now();

    try {
      const [metricsData, bottlenecksData] = await Promise.all([
        fetchJSON(METRICS_URL, controller.signal),
        fetchJSON(BOTTLENECKS_URL, controller.signal),
      ]);

      if (!metricsData || typeof metricsData !== "object" || Array.isArray(metricsData)) {
        throw new Error("/metrics returned an unexpected payload");
      }
      if (!Array.isArray(bottlenecksData)) {
        throw new Error("/bottlenecks returned an unexpected payload");
      }

      consecutiveErrors = 0;
      const rttMs = performance.now() - started;
      renderSnapshot(metricsData, bottlenecksData, new Date(), rttMs);
    } catch (err) {
      if (err && err.name === "AbortError") {
        return;
      }
      renderError(err);
    } finally {
      if (activeController === controller) {
        activeController = null;
      }
      inFlight = false;
      dom.refreshBtn.disabled = false;
    }
  }

  function startPolling() {
    if (pollTimerId !== null) {
      return;
    }
    pollTimerId = window.setInterval(refresh, POLL_INTERVAL_MS);
  }

  function stopPolling() {
    if (pollTimerId !== null) {
      window.clearInterval(pollTimerId);
      pollTimerId = null;
    }
    if (activeController) {
      activeController.abort();
      activeController = null;
    }
  }

  dom.refreshBtn.addEventListener("click", refresh);
  window.addEventListener("beforeunload", stopPolling);
  window.addEventListener("pagehide", stopPolling);
  window.addEventListener("pageshow", function (event) {
    if (event.persisted) {
      startPolling();
      refresh();
    }
  });

  refresh();
  startPolling();
})();
