package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/config"
	"github.com/TiClass322/bch-solo-pool/internal/guard"
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
	"github.com/TiClass322/bch-solo-pool/internal/store"
	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

type poolSink struct {
	logger *slog.Logger
	store  *store.Store
}

func (s *poolSink) OnShare(ev stratum.ShareEvent) {
	recCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	newBest, err := s.store.RecordShare(recCtx, ev)
	if err != nil {
		s.logger.Warn("persist share failed", "worker", ev.Worker, "err", err)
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
		return
	}

	if newBest {
		pct := 0.0
		if ev.NetworkDiff > 0 {
			pct = (ev.ShareDiff / ev.NetworkDiff) * 100
		}
		snap, snapErr := s.store.Snapshot(recCtx, time.Now())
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
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.LoadFromEnvAndFlags(os.Args[1:], os.Getenv)
	if err != nil {
		logger.Error("configuration error", "err", err)
		os.Exit(1)
	}
	logger.Info("starting bch-solo-pool", "config", cfg.RedactedString())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.SQLitePath)
	if err != nil {
		logger.Error("failed to open sqlite store", "path", cfg.SQLitePath, "err", err)
		os.Exit(1)
	}
	defer func() {
		if err := st.Close(); err != nil {
			logger.Warn("sqlite close error", "err", err)
		}
	}()

	if snap, err := st.Snapshot(ctx, time.Now()); err == nil {
		logger.Info("loaded persisted state",
			"sqlite_path", cfg.SQLitePath,
			"best_share", fmt.Sprintf("%.6g", snap.BestShare),
			"blocks_found", snap.BlocksFound,
			"total_accepted", snap.TotalAccepted,
		)
	}

	connGuard := guard.New(guard.Config{
		MaxConnsPerIP: cfg.MaxConnsPerIP,
		AllowCIDRs:    cfg.AllowCIDRs,
	})

	var node rpc.NodeClient
	initialDiff := cfg.InitialDiff

	if cfg.Demo {
		// 0x1e0fffff yields ~1M hashes/block (network diff ~2.4e-4) for responsive local CPU demos.
		node = rpc.NewMockNode(rpc.MockNodeConfig{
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
			os.Exit(1)
		}
		logger.Info("connected to BCHN node",
			"chain", info.Chain,
			"blocks", info.Blocks,
			"pruned", info.Pruned,
			"difficulty", info.Difficulty,
		)
		node = client
	}

	sink := &poolSink{
		logger: logger,
		store:  st,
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
		os.Exit(1)
	}

	if _, err := jm.Refresh(ctx); err != nil {
		logger.Error("initial getblocktemplate failed", "err", err)
		os.Exit(1)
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
		os.Exit(1)
	}

	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				connGuard.Cleanup(30 * time.Minute)
			}
		}
	}()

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
		os.Exit(1)
	}

	wg.Wait()
	logger.Info("bch-solo-pool stopped cleanly")
}
