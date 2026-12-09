package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/loadgen"
)

func main() {
	var cfg loadgen.Config
	var markdown bool

	flag.StringVar(&cfg.Target, "target", "127.0.0.1:3333", "Stratum pool host:port")
	flag.IntVar(&cfg.Workers, "workers", 100, "concurrent virtual Stratum miners")
	flag.DurationVar(&cfg.Duration, "duration", 15*time.Second, "benchmark measurement duration")
	flag.Float64Var(&cfg.RatePerWorker, "rate-per-worker", 1.0, "submits/sec per virtual worker")
	flag.Float64Var(&cfg.InvalidRatio, "invalid-ratio", 0.0, "fraction [0..1] of intentionally invalid submits")
	flag.BoolVar(&cfg.VersionRolling, "version-rolling", true, "negotiate BIP320 version-rolling")
	flag.DurationVar(&cfg.RampUp, "ramp-up", time.Second, "ramp-up duration across workers")
	flag.DurationVar(&cfg.DialTimeout, "dial-timeout", 5*time.Second, "TCP dial timeout")
	flag.BoolVar(&markdown, "markdown", false, "output report as Markdown table")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	logger.Info("starting Stratum v1 load benchmark",
		"target", cfg.Target,
		"workers", cfg.Workers,
		"duration", cfg.Duration,
		"rate_per_worker", cfg.RatePerWorker,
		"invalid_ratio", cfg.InvalidRatio,
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rep, err := loadgen.Run(ctx, cfg)
	if err != nil {
		logger.Error("loadgen failed", "err", err)
		os.Exit(1)
	}

	if markdown {
		fmt.Println()
		fmt.Print(rep.FormatMarkdown())
		return
	}

	fmt.Printf("\n=== Stratum v1 Load Benchmark ===\n")
	fmt.Printf("Workers:     %d / %d connected (connect errors: %d)\n", rep.WorkersConnected, rep.WorkersRequested, rep.ConnectErrors)
	fmt.Printf("Elapsed:     %s\n", rep.Elapsed.Round(time.Millisecond))
	fmt.Printf("Submits:     %d sent (%.2f shares/sec)\n", rep.SubmitsSent, rep.ThroughputSPS)
	fmt.Printf("Outcomes:    accepted=%d rejected=%d stale=%d duplicate=%d errors=%d\n",
		rep.Accepted, rep.Rejected, rep.Stale, rep.Duplicate, rep.Errors)
	fmt.Printf("Latency:     p50=%s p95=%s p99=%s max=%s\n",
		rep.P50.Round(time.Microsecond),
		rep.P95.Round(time.Microsecond),
		rep.P99.Round(time.Microsecond),
		rep.Max.Round(time.Microsecond),
	)
}
