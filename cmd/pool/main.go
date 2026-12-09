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
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

type logSink struct {
	logger    *slog.Logger
	mu        sync.Mutex
	bestShare float64
}

func (s *logSink) OnShare(ev stratum.ShareEvent) {
	if ev.Status != stratum.ShareAccepted {
		s.logger.Debug("share not accepted",
			"worker", ev.Worker,
			"status", ev.Status,
			"reason", ev.RejectReason,
		)
		return
	}

	s.mu.Lock()
	isNewBest := ev.ShareDiff > s.bestShare
	if isNewBest {
		s.bestShare = ev.ShareDiff
	}
	s.mu.Unlock()

	if ev.IsBlock {
		s.logger.Info("SOLO BLOCK FOUND",
			"height", ev.BlockHeight,
			"hash", ev.BlockHash,
			"worker", ev.Worker,
			"reward_bch", float64(ev.RewardSatoshis)/1e8,
		)
		return
	}
	if isNewBest {
		pct := 0.0
		if ev.NetworkDiff > 0 {
			pct = (ev.ShareDiff / ev.NetworkDiff) * 100
		}
		s.logger.Info("new best share",
			"worker", ev.Worker,
			"share_diff", fmt.Sprintf("%.6g", ev.ShareDiff),
			"network_pct", fmt.Sprintf("%.4f%%", pct),
		)
		return
	}
	s.logger.Debug("share accepted",
		"worker", ev.Worker,
		"share_diff", fmt.Sprintf("%.6g", ev.ShareDiff),
		"worker_diff", fmt.Sprintf("%.6g", ev.WorkerDiff),
	)
}

func (s *logSink) OnWorkerConnect(worker, remoteAddr string) {
	s.logger.Info("worker connected", "worker", worker, "remote", remoteAddr)
}

func (s *logSink) OnWorkerDisconnect(worker, remoteAddr string) {
	s.logger.Info("worker disconnected", "worker", worker, "remote", remoteAddr)
}

func (s *logSink) OnNewTemplate(height int64, prevHash string, networkDiff float64) {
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

	sink := &logSink{logger: logger}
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
		Sink:        sink,
		Logger:      logger,
	})
	if err != nil {
		logger.Error("init stratum server failed", "err", err)
		os.Exit(1)
	}

	var wg sync.WaitGroup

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
