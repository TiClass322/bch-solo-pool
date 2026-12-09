package loadgen

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/guard"
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

func TestComputePercentiles(t *testing.T) {
	p50, p95, p99, max := ComputePercentiles(nil)
	if p50 != 0 || p95 != 0 || p99 != 0 || max != 0 {
		t.Fatalf("expected zeros for empty slice")
	}

	samples := make([]time.Duration, 100)
	for i := 0; i < 100; i++ {
		samples[i] = time.Duration(100-i) * time.Millisecond // unsorted 100ms..1ms
	}
	p50, p95, p99, max = ComputePercentiles(samples)
	if p50 != 50*time.Millisecond || p95 != 95*time.Millisecond || p99 != 99*time.Millisecond || max != 100*time.Millisecond {
		t.Fatalf("unexpected percentiles: p50=%v p95=%v p99=%v max=%v", p50, p95, p99, max)
	}
}

func startBenchPool(t *testing.T, g *guard.Guard, bits uint32, initDiff float64) (*stratum.Server, context.CancelFunc) {
	t.Helper()
	spk, err := bch.DecodeAddressToScriptPubKey("bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", bch.NetworkRegtest)
	if err != nil {
		t.Fatalf("DecodeAddressToScriptPubKey: %v", err)
	}
	mock := rpc.NewMockNode(rpc.MockNodeConfig{StartHeight: 501, Bits: bits})
	jm, err := stratum.NewJobManager(stratum.JobManagerConfig{
		Node:               mock,
		PayoutScriptPubKey: spk,
		PollInterval:       30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewJobManager: %v", err)
	}
	if _, err := jm.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	srv, err := stratum.NewServer(stratum.ServerConfig{
		ListenAddr:  "127.0.0.1:0",
		InitialDiff: initDiff,
		MinDiff:     1e-12,
		JobManager:  jm,
		NodeClient:  mock,
		Guard:       g,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go jm.Run(ctx)
	go func() { _ = srv.Start(ctx) }()

	for srv.Addr() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	return srv, cancel
}

func TestLoadGenAgainstPool(t *testing.T) {
	g := guard.New(guard.Config{
		MaxConnsPerIP:    100,
		SubmitRatePerSec: 1000,
		SubmitBurst:      2000,
	})
	srv, cancel := startBenchPool(t, g, 0x207fffff, 1e-10)
	defer cancel()

	rep, err := Run(context.Background(), Config{
		Target:         srv.Addr().String(),
		Workers:        40,
		Duration:       2500 * time.Millisecond,
		RatePerWorker:  4,
		VersionRolling: true,
		RampUp:         200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("loadgen.Run failed: %v", err)
	}

	if rep.WorkersConnected != 40 || rep.ConnectErrors != 0 {
		t.Fatalf("expected 40/40 connected, got %+v", rep)
	}
	if rep.Accepted == 0 || rep.ThroughputSPS <= 0 {
		t.Fatalf("expected positive accepted shares and throughput, got %+v", rep)
	}
	if rep.P50 > rep.P95 || rep.P95 > rep.P99 || rep.P99 > rep.Max {
		t.Fatalf("non-monotonic latency percentiles: %+v", rep)
	}
	md := rep.FormatMarkdown()
	if !strings.Contains(md, "| Throughput |") || !strings.Contains(md, "40 / 40") {
		t.Fatalf("unexpected markdown report:\n%s", md)
	}
}

func TestLoadGenTriggersAntiFlood(t *testing.T) {
	g := guard.New(guard.Config{
		MaxConnsPerIP:    16,
		SubmitRatePerSec: 100,
		SubmitBurst:      200,
		InvalidLimit:     5,
		InvalidWindow:    time.Minute,
		BanDuration:      5 * time.Minute,
	})
	srv, cancel := startBenchPool(t, g, 0x207fffff, 1e-10)
	defer cancel()

	rep, err := Run(context.Background(), Config{
		Target:         srv.Addr().String(),
		Workers:        4,
		Duration:       1200 * time.Millisecond,
		RatePerWorker:  10,
		InvalidRatio:   1.0,
		VersionRolling: true,
		RampUp:         50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("loadgen.Run failed: %v", err)
	}

	if g.BannedCount() == 0 {
		t.Fatalf("expected anti-flood guard to ban abusive IP, banned=%d", g.BannedCount())
	}
	if rep.Rejected+rep.Errors == 0 {
		t.Fatalf("expected rejected/dropped submits under 100%% invalid ratio, got %+v", rep)
	}
}
