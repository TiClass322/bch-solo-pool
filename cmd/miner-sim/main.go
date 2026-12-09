package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/TiClass322/bch-solo-pool/internal/minersim"
)

func main() {
	var cfg minersim.Config
	flag.StringVar(&cfg.PoolAddr, "pool", "127.0.0.1:3333", "Stratum pool host:port")
	flag.StringVar(&cfg.Worker, "worker", "rig-01", "Stratum worker name")
	flag.IntVar(&cfg.Threads, "threads", 2, "CPU hashing goroutines")
	flag.BoolVar(&cfg.EnableVersionRolling, "version-rolling", true, "negotiate BIP320 version-rolling")
	flag.Int64Var(&cfg.MaxShares, "max-shares", 0, "stop after N accepted shares (0 = unlimited)")
	flag.Int64Var(&cfg.MaxBlocks, "max-blocks", 0, "stop after N found blocks (0 = unlimited)")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg.Logger = logger

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("starting BCH Stratum CPU simulator",
		"pool", cfg.PoolAddr,
		"worker", cfg.Worker,
		"threads", cfg.Threads,
		"version_rolling", cfg.EnableVersionRolling,
	)

	m := minersim.New(cfg)
	if err := m.Run(ctx); err != nil {
		logger.Error("miner-sim exited with error", "err", err)
		os.Exit(1)
	}
	st := m.Stats()
	logger.Info("miner-sim stopped",
		"accepted", st.Accepted,
		"rejected", st.Rejected,
		"blocks", st.Blocks,
		"hashes", st.Hashes,
	)
}
