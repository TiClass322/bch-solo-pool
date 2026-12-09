package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/store"
)

//go:embed static/*
var staticFS embed.FS

const maxSSEClients = 64

// RuntimeInfo supplies live point-in-time pool state outside SQLite.
type RuntimeInfo struct {
	Height          int64
	NetworkDiff     float64
	ConnectedMiners int
	BannedIPs       int
}

// PoissonOdds summarizes solo block-finding expectations under a Poisson process.
type PoissonOdds struct {
	ExpectedSeconds float64 `json:"expected_seconds"`
	Chance24hPct    float64 `json:"chance_24h_pct"`
	Chance30dPct    float64 `json:"chance_30d_pct"`
	Chance365dPct   float64 `json:"chance_365d_pct"`
}

// StatusResponse is the JSON payload returned by GET /api/status and SSE status events.
type StatusResponse struct {
	Network         bch.Network         `json:"network"`
	Demo            bool                `json:"demo"`
	PayoutAddress   string              `json:"payout_address"`
	StratumPort     string              `json:"stratum_port"`
	UptimeSeconds   float64             `json:"uptime_seconds"`
	BlockHeight     int64               `json:"block_height"`
	NetworkDiff     float64             `json:"network_diff"`
	ConnectedMiners int                 `json:"connected_miners"`
	BannedIPs       int                 `json:"banned_ips"`
	Hashrate1m      float64             `json:"hashrate_1m_hs"`
	Hashrate5m      float64             `json:"hashrate_5m_hs"`
	Hashrate1h      float64             `json:"hashrate_1h_hs"`
	Hashrate24h     float64             `json:"hashrate_24h_hs"`
	BestShare       float64             `json:"best_share"`
	BestShareWorker string              `json:"best_share_worker"`
	TotalAccepted   int64               `json:"total_accepted"`
	TotalRejected   int64               `json:"total_rejected"`
	TotalStale      int64               `json:"total_stale"`
	TotalDup        int64               `json:"total_dup"`
	BlocksFound     int64               `json:"blocks_found"`
	Workers         []store.WorkerStats `json:"workers"`
	Odds            PoissonOdds         `json:"odds"`
}

// Config configures the embedded HTTP dashboard and SSE server.
type Config struct {
	Store         *store.Store
	Network       bch.Network
	PayoutAddress string
	StratumPort   string
	Demo          bool
	StartedAt     time.Time
	RuntimeStats  func() RuntimeInfo
	Logger        *slog.Logger
}

// Server serves the embedded dashboard UI, JSON API endpoints, and SSE live telemetry stream.
type Server struct {
	cfg     Config
	static  http.Handler
	logger  *slog.Logger
	started time.Time

	sseMu      sync.Mutex
	sseClients map[chan struct{}]struct{}
}

// NewServer creates a web dashboard Server.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("store is required")
	}
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("embed static fs: %w", err)
	}
	if cfg.StratumPort == "" {
		cfg.StratumPort = "3333"
	}
	started := cfg.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		cfg:        cfg,
		static:     http.FileServer(http.FS(sub)),
		logger:     logger,
		started:    started,
		sseClients: make(map[chan struct{}]struct{}),
	}, nil
}

// ComputePoissonOdds computes mean block wait and 24h/30d/365d solo block probabilities:
// P(>=1) = 1 - exp(-T / E[T]), where E[T] = (networkDiff * 2^32) / hashrateHS.
func ComputePoissonOdds(hashrateHS, networkDiff float64) PoissonOdds {
	if hashrateHS <= 0 || networkDiff <= 0 || math.IsNaN(hashrateHS) || math.IsNaN(networkDiff) {
		return PoissonOdds{}
	}
	expectedSec := (networkDiff * math.Exp2(32)) / hashrateHS
	if expectedSec <= 0 || math.IsInf(expectedSec, 0) {
		return PoissonOdds{}
	}
	chancePct := func(periodSec float64) float64 {
		return (1.0 - math.Exp(-periodSec/expectedSec)) * 100.0
	}
	return PoissonOdds{
		ExpectedSeconds: expectedSec,
		Chance24hPct:    chancePct(86400),
		Chance30dPct:    chancePct(30 * 86400),
		Chance365dPct:   chancePct(365 * 86400),
	}
}

// BroadcastUpdate wakes connected SSE streams to emit a fresh status snapshot immediately.
func (s *Server) BroadcastUpdate() {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	for ch := range s.sseClients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Handler returns the HTTP router wrapped in strict security headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/blocks", s.handleBlocks)
	mux.HandleFunc("/api/events", s.handleSSE)
	mux.Handle("/", s.static)
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "geolocation=(), camera=(), microphone=()")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) buildStatus(ctx context.Context) (StatusResponse, error) {
	now := time.Now()
	snap, err := s.cfg.Store.Snapshot(ctx, now)
	if err != nil {
		return StatusResponse{}, err
	}
	var rt RuntimeInfo
	if s.cfg.RuntimeStats != nil {
		rt = s.cfg.RuntimeStats()
	}

	hrForOdds := snap.Hashrate5m
	if hrForOdds <= 0 {
		hrForOdds = snap.Hashrate1m
	}
	workers := snap.Workers
	if workers == nil {
		workers = []store.WorkerStats{}
	}

	return StatusResponse{
		Network:         s.cfg.Network,
		Demo:            s.cfg.Demo,
		PayoutAddress:   s.cfg.PayoutAddress,
		StratumPort:     s.cfg.StratumPort,
		UptimeSeconds:   now.Sub(s.started).Seconds(),
		BlockHeight:     rt.Height,
		NetworkDiff:     rt.NetworkDiff,
		ConnectedMiners: rt.ConnectedMiners,
		BannedIPs:       rt.BannedIPs,
		Hashrate1m:      snap.Hashrate1m,
		Hashrate5m:      snap.Hashrate5m,
		Hashrate1h:      snap.Hashrate1h,
		Hashrate24h:     snap.Hashrate24h,
		BestShare:       snap.BestShare,
		BestShareWorker: snap.BestShareWorker,
		TotalAccepted:   snap.TotalAccepted,
		TotalRejected:   snap.TotalRejected,
		TotalStale:      snap.TotalStale,
		TotalDup:        snap.TotalDup,
		BlocksFound:     snap.BlocksFound,
		Workers:         workers,
		Odds:            ComputePoissonOdds(hrForOdds, rt.NetworkDiff),
	}, nil
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	resp, err := s.buildStatus(r.Context())
	if err != nil {
		s.logger.Warn("build status failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hours := 24
	if raw := r.URL.Query().Get("hours"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			hours = parsed
		}
	}
	if hours < 1 {
		hours = 1
	}
	if hours > 168 {
		hours = 168
	}
	buckets, err := s.cfg.Store.HistoryBuckets(r.Context(), time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		s.logger.Warn("query history failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if buckets == nil {
		buckets = []store.HashrateBucket{}
	}
	writeJSON(w, buckets)
}

func (s *Server) handleBlocks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = parsed
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	blocks, err := s.cfg.Store.RecentBlocks(r.Context(), limit)
	if err != nil {
		s.logger.Warn("query blocks failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if blocks == nil {
		blocks = []store.BlockRecord{}
	}
	writeJSON(w, blocks)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	ch := make(chan struct{}, 1)
	s.sseMu.Lock()
	if len(s.sseClients) >= maxSSEClients {
		s.sseMu.Unlock()
		http.Error(w, "too many live dashboard streams", http.StatusServiceUnavailable)
		return
	}
	s.sseClients[ch] = struct{}{}
	s.sseMu.Unlock()

	defer func() {
		s.sseMu.Lock()
		delete(s.sseClients, ch)
		s.sseMu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sendStatus := func() bool {
		resp, err := s.buildStatus(r.Context())
		if err != nil {
			return false
		}
		payload, err := json.Marshal(resp)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: status\ndata: %s\n\n", payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !sendStatus() {
		return
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	const minEventInterval = 250 * time.Millisecond
	lastSent := time.Now()
	var pendingTimer *time.Timer
	var pendingC <-chan time.Time
	defer func() {
		if pendingTimer != nil {
			pendingTimer.Stop()
		}
	}()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			since := time.Since(lastSent)
			if since >= minEventInterval {
				if pendingTimer != nil {
					pendingTimer.Stop()
					pendingC = nil
				}
				if !sendStatus() {
					return
				}
				lastSent = time.Now()
			} else if pendingC == nil {
				wait := minEventInterval - since
				if pendingTimer == nil {
					pendingTimer = time.NewTimer(wait)
				} else {
					pendingTimer.Reset(wait)
				}
				pendingC = pendingTimer.C
			}
		case <-pendingC:
			pendingC = nil
			if !sendStatus() {
				return
			}
			lastSent = time.Now()
		case <-ticker.C:
			if pendingTimer != nil {
				pendingTimer.Stop()
				pendingC = nil
			}
			if !sendStatus() {
				return
			}
			lastSent = time.Now()
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
