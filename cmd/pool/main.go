package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	httppprof "net/http/pprof"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/config"
	"github.com/TiClass322/bch-solo-pool/internal/guard"
	"github.com/TiClass322/bch-solo-pool/internal/metrics"
	"github.com/TiClass322/bch-solo-pool/internal/notify"
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
	"github.com/TiClass322/bch-solo-pool/internal/store"
	"github.com/TiClass322/bch-solo-pool/internal/stratum"
	"github.com/TiClass322/bch-solo-pool/internal/web"
)

type instrumentedNode struct {
	inner   rpc.NodeClient
	metrics *metrics.Metrics
}

func (n *instrumentedNode) GetBlockTemplate(ctx context.Context, longPollID string) (*rpc.BlockTemplate, error) {
	start := time.Now()
	tpl, err := n.inner.GetBlockTemplate(ctx, longPollID)
	// Only record non-blocking getblocktemplate calls; long-poll waits measure block interval, not RPC latency.
	if err == nil && longPollID == "" && n.metrics != nil {
		n.metrics.ObserveGBTLatency(time.Since(start))
	}
	return tpl, err
}

func (n *instrumentedNode) SubmitBlock(ctx context.Context, blockHex string) error {
	return n.inner.SubmitBlock(ctx, blockHex)
}

func (n *instrumentedNode) GetBlockchainInfo(ctx context.Context) (*rpc.BlockchainInfo, error) {
	return n.inner.GetBlockchainInfo(ctx)
}

type poolSink struct {
	logger  *slog.Logger
	store   *store.Store
	metrics *metrics.Metrics
	tg      *notify.Telegram
	web     atomic.Pointer[web.Server]
	notifyWG sync.WaitGroup

	mu          sync.RWMutex
	height      int64
	networkDiff float64
}

func (s *poolSink) setWeb(w *web.Server) {
	s.web.Store(w)
}

func (s *poolSink) templateState() (int64, float64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.height, s.networkDiff
}

func (s *poolSink) OnShare(ev stratum.ShareEvent) {
	recCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	newBest, err := s.store.RecordShare(recCtx, ev)
	if err != nil {
		s.logger.Warn("persist share failed", "worker", ev.Worker, "err", err)
	}

	snap, snapErr := s.store.Snapshot(recCtx, time.Now())
	if s.metrics != nil {
		best := 0.0
		if ev.Status == stratum.ShareAccepted {
			best = ev.ShareDiff
		}
		if snapErr == nil && snap.BestShare > best {
			best = snap.BestShare
		}
		s.metrics.RecordShare(ev, best)
	}
	if w := s.web.Load(); w != nil {
		w.BroadcastUpdate()
	}

	if ev.Status != stratum.ShareAccepted {
		s.logger.Debug("share not accepted",
			"worker", ev.Worker,
			"status", ev.Status,
			"reason", ev.RejectReason,
		)
		return
	}

	if ev.IsBlock {
		s.logger.Info("SOLO BLOCK FOUND",
			"height", ev.BlockHeight,
			"hash", ev.BlockHash,
			"worker", ev.Worker,
			"reward_bch", float64(ev.RewardSatoshis)/1e8,
		)
		if s.tg != nil && s.tg.Enabled() {
			s.notifyWG.Add(1)
			go func() {
				defer s.notifyWG.Done()
				nCtx, nCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer nCancel()
				if err := s.tg.NotifyBlockFound(nCtx, ev.BlockHeight, ev.BlockHash, ev.Worker, ev.RewardSatoshis); err != nil {
					s.logger.Warn("telegram block alert failed", "err", err)
				}
			}()
		}
		return
	}

	if newBest {
		pct := 0.0
		if ev.NetworkDiff > 0 {
			pct = (ev.ShareDiff / ev.NetworkDiff) * 100
		}
		hr1m := 0.0
		if snapErr == nil {
			hr1m = snap.Hashrate1m
		}
		s.logger.Info("new all-time best share",
			"worker", ev.Worker,
			"share_diff", fmt.Sprintf("%.6g", ev.ShareDiff),
			"network_pct", fmt.Sprintf("%.4f%%", pct),
			"hashrate_1m_hs", fmt.Sprintf("%.3g", hr1m),
		)
		if s.tg != nil && s.tg.Enabled() {
			s.notifyWG.Add(1)
			go func() {
				defer s.notifyWG.Done()
				nCtx, nCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer nCancel()
				if _, err := s.tg.NotifyBestShare(nCtx, ev.Worker, ev.ShareDiff, ev.NetworkDiff); err != nil {
					s.logger.Warn("telegram best-share alert failed", "err", err)
				}
			}()
		}
		return
	}

	s.logger.Debug("share accepted",
		"worker", ev.Worker,
		"share_diff", fmt.Sprintf("%.6g", ev.ShareDiff),
		"worker_diff", fmt.Sprintf("%.6g", ev.WorkerDiff),
	)
}

func (s *poolSink) OnWorkerConnect(worker, remoteAddr string) {
	s.logger.Info("worker connected", "worker", worker, "remote", remoteAddr)
}

func (s *poolSink) OnWorkerDisconnect(worker, remoteAddr string) {
	s.logger.Info("worker disconnected", "worker", worker, "remote", remoteAddr)
}

func (s *poolSink) OnNewTemplate(height int64, prevHash string, networkDiff float64) {
	s.mu.Lock()
	s.height = height
	s.networkDiff = networkDiff
	s.mu.Unlock()

	if w := s.web.Load(); w != nil {
		w.BroadcastUpdate()
	}

	shortPrev := prevHash
	if len(shortPrev) > 16 {
		shortPrev = shortPrev[:16] + "..."
	}
	s.logger.Info("new block template",
		"height", height,
		"prev", shortPrev,
		"network_diff", fmt.Sprintf("%.6g", networkDiff),
	)
}

func main() {
	os.Exit(run())
}

func run() int {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.LoadFromEnvAndFlags(os.Args[1:], os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(config.Usage())
			return 0
		}
		logger.Error("configuration error", "err", err)
		return 1
	}
	logger.Info("starting bch-solo-pool", "config", cfg.RedactedString())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.SQLitePath)
	if err != nil {
		logger.Error("failed to open sqlite store", "path", cfg.SQLitePath, "err", err)
		return 1
	}
	defer func() {
		if err := st.Close(); err != nil {
			logger.Warn("sqlite close error", "err", err)
		}
	}()

	promMetrics := metrics.New()

	if snap, err := st.Snapshot(ctx, time.Now()); err == nil {
		logger.Info("loaded persisted state",
			"sqlite_path", cfg.SQLitePath,
			"best_share", fmt.Sprintf("%.6g", snap.BestShare),
			"blocks_found", snap.BlocksFound,
			"total_accepted", snap.TotalAccepted,
		)
		promMetrics.SetBestShare(snap.BestShare)
		promMetrics.UpdateGauges(snap.Hashrate1m, snap.Hashrate5m, snap.Hashrate1h, snap.Hashrate24h, 0, 0, 0, 0)
	}

	burst := cfg.SubmitRatePerSec * 3
	if burst < 30.0 {
		burst = 30.0
	}
	connGuard := guard.New(guard.Config{
		MaxConnsPerIP:    cfg.MaxConnsPerIP,
		SubmitRatePerSec: cfg.SubmitRatePerSec,
		SubmitBurst:      burst,
		AllowCIDRs:       cfg.AllowCIDRs,
	})
	tg := notify.NewTelegram(notify.TelegramConfig{
		BotToken: cfg.TelegramBotToken,
		ChatID:   cfg.TelegramChatID,
		Logger:   logger,
	})
	if tg.Enabled() {
		logger.Info("Telegram alerts enabled")
	}

	var baseNode rpc.NodeClient
	initialDiff := cfg.InitialDiff

	if cfg.Demo {
		// 0x1e0fffff yields ~1M hashes/block (network diff ~2.4e-4) for responsive local CPU demos.
		baseNode = rpc.NewMockNode(rpc.MockNodeConfig{
			StartHeight:   501,
			Bits:          0x1e0fffff,
			CoinbaseValue: 312500000,
			Chain:         string(cfg.Network),
		})
		if initialDiff >= 1.0 {
			initialDiff = 0.00005
		}
		logger.Info("demo mode enabled: using built-in cryptographic MockNode", "initial_diff", initialDiff)
	} else {
		client := rpc.NewBCHNClient(cfg.RPCURL, cfg.RPCUser, cfg.RPCPass, nil)
		info, err := client.GetBlockchainInfo(ctx)
		if err != nil {
			logger.Error("failed to connect to BCHN RPC", "err", err)
			return 1
		}
		if !bch.MatchesNodeChain(cfg.Network, info.Chain) {
			logger.Error("BCHN network mismatch (check BCH_NETWORK / --network)",
				"node_chain", info.Chain,
				"configured_network", cfg.Network,
			)
			return 1
		}
		logger.Info("connected to BCHN node",
			"chain", info.Chain,
			"blocks", info.Blocks,
			"pruned", info.Pruned,
			"difficulty", info.Difficulty,
		)
		baseNode = client
	}

	node := &instrumentedNode{inner: baseNode, metrics: promMetrics}

	sink := &poolSink{
		logger:  logger,
		store:   st,
		metrics: promMetrics,
		tg:      tg,
	}
	jm, err := stratum.NewJobManager(stratum.JobManagerConfig{
		Node:               node,
		PayoutScriptPubKey: cfg.PayoutScriptPubKey,
		CoinbaseTag:        cfg.CoinbaseTag,
		ExtraNonce1Size:    4,
		ExtraNonce2Size:    4,
		PollInterval:       30 * time.Second,
		Sink:               sink,
		Logger:             logger,
	})
	if err != nil {
		logger.Error("init job manager failed", "err", err)
		return 1
	}

	if _, err := jm.Refresh(ctx); err != nil {
		logger.Error("initial getblocktemplate failed", "err", err)
		return 1
	}

	srv, err := stratum.NewServer(stratum.ServerConfig{
		ListenAddr:  cfg.StratumListen,
		InitialDiff: initialDiff,
		MinDiff:     1e-12,
		JobManager:  jm,
		NodeClient:  node,
		Guard:       connGuard,
		Sink:        sink,
		Logger:      logger,
	})
	if err != nil {
		logger.Error("init stratum server failed", "err", err)
		return 1
	}

	runtimeStatsFn := func() web.RuntimeInfo {
		h, nd := sink.templateState()
		return web.RuntimeInfo{
			Height:          h,
			NetworkDiff:     nd,
			ConnectedMiners: srv.ConnectedCount(),
			BannedIPs:       connGuard.BannedCount(),
		}
	}

	stratumPort := "3333"
	if _, port, splitErr := net.SplitHostPort(cfg.StratumListen); splitErr == nil && port != "" {
		stratumPort = port
	}

	webSrv, err := web.NewServer(web.Config{
		Store:         st,
		Network:       cfg.Network,
		PayoutAddress: cfg.PayoutAddress,
		StratumPort:   stratumPort,
		Demo:          cfg.Demo,
		StartedAt:     time.Now(),
		RuntimeStats:  runtimeStatsFn,
		Logger:        logger,
	})
	if err != nil {
		logger.Error("init web server failed", "err", err)
		return 1
	}
	sink.setWeb(webSrv)

	var wg sync.WaitGroup

	// Guard cleanup + Prometheus gauge refresh loop
	wg.Add(1)
	go func() {
		defer wg.Done()
		cleanTicker := time.NewTicker(5 * time.Minute)
		gaugeTicker := time.NewTicker(2 * time.Second)
		defer cleanTicker.Stop()
		defer gaugeTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-cleanTicker.C:
				connGuard.Cleanup(30 * time.Minute)
			case <-gaugeTicker.C:
				if snap, err := st.Snapshot(ctx, time.Now()); err == nil {
					rt := runtimeStatsFn()
					promMetrics.UpdateGauges(
						snap.Hashrate1m, snap.Hashrate5m, snap.Hashrate1h, snap.Hashrate24h,
						rt.ConnectedMiners, rt.BannedIPs, rt.Height, rt.NetworkDiff,
					)
				}
			}
		}
	}()

	// Web dashboard HTTP server (bind synchronously so port errors fail fast before starting Stratum)
	if cfg.WebListen != "" {
		webHandler := webSrv.Handler()
		if cfg.MetricsListen == cfg.WebListen {
			mux := http.NewServeMux()
			mux.Handle("/metrics", promMetrics.Handler())
			mux.Handle("/", webHandler)
			webHandler = mux
		}
		webLn, err := net.Listen("tcp", cfg.WebListen)
		if err != nil {
			logger.Error("failed to bind web dashboard port (try --web 127.0.0.1:18080)", "addr", cfg.WebListen, "err", err)
			stop()
			wg.Wait()
			return 1
		}
		httpSrv := &http.Server{
			Handler:           webHandler,
			ReadHeaderTimeout: 5 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		logger.Info("web dashboard listening", "url", "http://"+webLn.Addr().String())
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ctx.Done()
			shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shCtx)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := httpSrv.Serve(webLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("web server failed", "err", err)
				stop()
			}
		}()
	}

	// Dedicated Prometheus /metrics listener
	if cfg.MetricsListen != "" && cfg.MetricsListen != cfg.WebListen {
		mLn, err := net.Listen("tcp", cfg.MetricsListen)
		if err != nil {
			logger.Error("failed to bind prometheus metrics port (try --metrics 127.0.0.1:19090)", "addr", cfg.MetricsListen, "err", err)
			stop()
			wg.Wait()
			return 1
		}
		mMux := http.NewServeMux()
		mMux.Handle("/metrics", promMetrics.Handler())
		mSrv := &http.Server{
			Handler:           mMux,
			ReadHeaderTimeout: 5 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		logger.Info("prometheus metrics listening", "url", "http://"+mLn.Addr().String()+"/metrics")
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ctx.Done()
			shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = mSrv.Shutdown(shCtx)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := mSrv.Serve(mLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("metrics server failed", "err", err)
				stop()
			}
		}()
	}

	// Optional isolated pprof server (never attached to http.DefaultServeMux)
	if cfg.PprofListen != "" {
		pLn, err := net.Listen("tcp", cfg.PprofListen)
		if err != nil {
			logger.Error("failed to bind pprof port", "addr", cfg.PprofListen, "err", err)
			stop()
			wg.Wait()
			return 1
		}
		pMux := http.NewServeMux()
		pMux.HandleFunc("/debug/pprof/", httppprof.Index)
		pMux.HandleFunc("/debug/pprof/cmdline", httppprof.Cmdline)
		pMux.HandleFunc("/debug/pprof/profile", httppprof.Profile)
		pMux.HandleFunc("/debug/pprof/symbol", httppprof.Symbol)
		pMux.HandleFunc("/debug/pprof/trace", httppprof.Trace)
		pSrv := &http.Server{
			Handler:           pMux,
			ReadHeaderTimeout: 5 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		logger.Info("pprof server listening", "url", "http://"+pLn.Addr().String()+"/debug/pprof/")
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ctx.Done()
			shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = pSrv.Shutdown(shCtx)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := pSrv.Serve(pLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("pprof server failed", "err", err)
				stop()
			}
		}()
	}

	if !cfg.Demo && cfg.ZMQHashBlock != "" {
		watcher := rpc.NewZMQWatcher(cfg.ZMQHashBlock, logger)
		wg.Add(1)
		go func() {
			defer wg.Done()
			watcher.Run(ctx, func(_ string) {
				jm.NotifyNewBlock()
			})
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		jm.Run(ctx)
	}()

	if err := srv.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("stratum server exited with error", "err", err)
		stop()
		wg.Wait()
		sink.notifyWG.Wait()
		return 1
	}

	wg.Wait()
	sink.notifyWG.Wait()
	logger.Info("bch-solo-pool stopped cleanly")
	return 0
}
