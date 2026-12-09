package metrics

import (
	"net/http"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/stratum"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics exposes isolated Prometheus instrumentation for bch-solo-pool.
type Metrics struct {
	registry *prometheus.Registry

	sharesTotal     *prometheus.CounterVec
	blocksFound     prometheus.Counter
	hashrateHS      *prometheus.GaugeVec
	bestShareDiff   prometheus.Gauge
	networkDiff     prometheus.Gauge
	blockHeight     prometheus.Gauge
	connectedMiners prometheus.Gauge
	bannedIPs       prometheus.Gauge
	gbtLatency      prometheus.Histogram
}

// New creates an isolated Prometheus registry and registers all pool metrics.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := &Metrics{
		registry: reg,
		sharesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bchpool_shares_total",
			Help: "Total Stratum shares processed by status.",
		}, []string{"status"}),
		blocksFound: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "bchpool_blocks_found_total",
			Help: "Total solo blocks found and accepted by BCHN.",
		}),
		hashrateHS: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bchpool_hashrate_hs",
			Help: "Effective pool hashrate in hashes per second over sliding windows.",
		}, []string{"window"}),
		bestShareDiff: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bchpool_best_share_diff",
			Help: "All-time best share difficulty recorded by the pool.",
		}),
		networkDiff: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bchpool_network_difficulty",
			Help: "Current BCH network difficulty from active block template.",
		}),
		blockHeight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bchpool_block_height",
			Help: "Current candidate block height.",
		}),
		connectedMiners: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bchpool_connected_miners",
			Help: "Number of active Stratum TCP sessions.",
		}),
		bannedIPs: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bchpool_banned_ips",
			Help: "Number of currently banned source IPs.",
		}),
		gbtLatency: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "bchpool_gbt_latency_seconds",
			Help:    "Latency of BCHN getblocktemplate RPC calls in seconds.",
			Buckets: prometheus.DefBuckets,
		}),
	}

	reg.MustRegister(
		m.sharesTotal,
		m.blocksFound,
		m.hashrateHS,
		m.bestShareDiff,
		m.networkDiff,
		m.blockHeight,
		m.connectedMiners,
		m.bannedIPs,
		m.gbtLatency,
	)

	// Pre-initialize label combinations so Prometheus always exports zeroed counters.
	for _, st := range []stratum.ShareStatus{
		stratum.ShareAccepted,
		stratum.ShareRejected,
		stratum.ShareStale,
		stratum.ShareDuplicate,
	} {
		m.sharesTotal.WithLabelValues(string(st))
	}
	for _, w := range []string{"1m", "5m", "1h", "24h"} {
		m.hashrateHS.WithLabelValues(w).Set(0)
	}

	return m
}

// Handler returns the HTTP handler serving /metrics in Prometheus exposition format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// RecordShare increments share/block counters and updates best-share gauge.
func (m *Metrics) RecordShare(ev stratum.ShareEvent, allTimeBest float64) {
	status := string(ev.Status)
	if status == "" {
		status = string(stratum.ShareRejected)
	}
	m.sharesTotal.WithLabelValues(status).Inc()
	if ev.IsBlock {
		m.blocksFound.Inc()
	}
	if allTimeBest > 0 {
		m.bestShareDiff.Set(allTimeBest)
	}
}

// ObserveGBTLatency records the duration of a getblocktemplate RPC call.
func (m *Metrics) ObserveGBTLatency(d time.Duration) {
	m.gbtLatency.Observe(d.Seconds())
}

// SetBestShare updates the all-time best share difficulty gauge directly (e.g. on startup hydration).
func (m *Metrics) SetBestShare(diff float64) {
	if diff > 0 {
		m.bestShareDiff.Set(diff)
	}
}

// UpdateGauges refreshes live point-in-time pool gauges.
func (m *Metrics) UpdateGauges(hash1m, hash5m, hash1h, hash24h float64, connectedMiners, bannedIPs int, height int64, netDiff float64) {
	m.hashrateHS.WithLabelValues("1m").Set(hash1m)
	m.hashrateHS.WithLabelValues("5m").Set(hash5m)
	m.hashrateHS.WithLabelValues("1h").Set(hash1h)
	m.hashrateHS.WithLabelValues("24h").Set(hash24h)
	m.connectedMiners.Set(float64(connectedMiners))
	m.bannedIPs.Set(float64(bannedIPs))
	if height > 0 {
		m.blockHeight.Set(float64(height))
	}
	if netDiff > 0 {
		m.networkDiff.Set(netDiff)
	}
}
