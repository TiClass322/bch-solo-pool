package guard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

func TestGuardCIDRAndConnectionCap(t *testing.T) {
	cidr := netip.MustParsePrefix("192.168.1.0/24")
	g := New(Config{
		MaxConnsPerIP: 2,
		AllowCIDRs:    []netip.Prefix{cidr},
	})

	// Disallowed IP fails closed.
	outside := netip.MustParseAddr("10.0.0.5")
	if err := g.AllowConnect(outside); !errors.Is(err, ErrIPNotAllowed) {
		t.Fatalf("expected ErrIPNotAllowed, got %v", err)
	}

	// IPv4-mapped IPv6 address must unmap and match IPv4 CIDR.
	insideMapped := netip.MustParseAddr("::ffff:192.168.1.42")
	if err := g.AllowConnect(insideMapped); err != nil {
		t.Fatalf("expected first conn allowed, got %v", err)
	}
	if err := g.AllowConnect(netip.MustParseAddr("192.168.1.42")); err != nil {
		t.Fatalf("expected second conn allowed, got %v", err)
	}
	if err := g.AllowConnect(netip.MustParseAddr("192.168.1.42")); !errors.Is(err, ErrTooManyConnections) {
		t.Fatalf("expected ErrTooManyConnections on 3rd conn, got %v", err)
	}

	if g.ActiveConnections() != 2 {
		t.Fatalf("expected 2 active connections, got %d", g.ActiveConnections())
	}

	g.ReleaseConnect(insideMapped)
	if err := g.AllowConnect(netip.MustParseAddr("192.168.1.42")); err != nil {
		t.Fatalf("expected conn allowed after ReleaseConnect, got %v", err)
	}
}

func TestGuardTokenBucketAndBanExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	g := New(Config{
		SubmitRatePerSec: 2.0,
		SubmitBurst:      3.0,
		InvalidLimit:     3,
		InvalidWindow:    time.Minute,
		BanDuration:      10 * time.Minute,
		Clock:            func() time.Time { return now },
	})

	ip := netip.MustParseAddr("203.0.113.10")

	// Drain 3 burst tokens.
	for i := 0; i < 3; i++ {
		if !g.AllowSubmit(ip) {
			t.Fatalf("expected burst token %d allowed", i)
		}
	}
	if g.AllowSubmit(ip) {
		t.Fatalf("expected 4th immediate submit rate-limited")
	}

	// Advance 1 second -> refills 2 tokens.
	now = now.Add(time.Second)
	if !g.AllowSubmit(ip) || !g.AllowSubmit(ip) {
		t.Fatalf("expected 2 refilled tokens allowed")
	}
	if g.AllowSubmit(ip) {
		t.Fatalf("expected 3rd submit after 1s refill rate-limited")
	}

	// Trigger ban after 3 invalid strikes.
	if g.RecordInvalid(ip) || g.RecordInvalid(ip) {
		t.Fatalf("should not ban before reaching InvalidLimit=3")
	}
	if !g.RecordInvalid(ip) {
		t.Fatalf("expected ban on 3rd invalid strike")
	}
	if !g.IsBanned(ip) || g.BannedCount() != 1 || g.TotalBans() != 1 {
		t.Fatalf("unexpected ban counters: banned=%v count=%d total=%d", g.IsBanned(ip), g.BannedCount(), g.TotalBans())
	}
	if err := g.AllowConnect(ip); !errors.Is(err, ErrIPBanned) {
		t.Fatalf("expected ErrIPBanned while ban active, got %v", err)
	}
	if g.AllowSubmit(ip) {
		t.Fatalf("expected AllowSubmit false while banned")
	}

	// Advance past BanDuration -> ban expires.
	now = now.Add(11 * time.Minute)
	if g.IsBanned(ip) {
		t.Fatalf("expected ban expired")
	}
	if err := g.AllowConnect(ip); err != nil {
		t.Fatalf("expected AllowConnect after ban expiry, got %v", err)
	}
	g.ReleaseConnect(ip)

	// Cleanup evicts idle entries after TTL.
	now = now.Add(31 * time.Minute)
	if removed := g.Cleanup(30 * time.Minute); removed != 1 {
		t.Fatalf("expected 1 entry cleaned up, got %d", removed)
	}
}

func TestGuardWiredToStratumDisconnectsAbuser(t *testing.T) {
	spk, err := bch.DecodeAddressToScriptPubKey("bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", bch.NetworkRegtest)
	if err != nil {
		t.Fatalf("DecodeAddressToScriptPubKey: %v", err)
	}

	mock := rpc.NewMockNode(rpc.MockNodeConfig{StartHeight: 501, Bits: 0x207fffff})
	jm, err := stratum.NewJobManager(stratum.JobManagerConfig{
		Node:               mock,
		PayoutScriptPubKey: spk,
		PollInterval:       10 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewJobManager: %v", err)
	}
	if _, err := jm.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	g := New(Config{
		MaxConnsPerIP: 8,
		InvalidLimit:  3,
		InvalidWindow: time.Minute,
		BanDuration:   5 * time.Minute,
	})

	srv, err := stratum.NewServer(stratum.ServerConfig{
		ListenAddr:  "127.0.0.1:0",
		InitialDiff: 1e-10,
		MinDiff:     1e-12,
		JobManager:  jm,
		NodeClient:  mock,
		Guard:       g,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go jm.Run(ctx)
	go func() { _ = srv.Start(ctx) }()

	for srv.Addr() == nil {
		time.Sleep(10 * time.Millisecond)
	}

	conn, err := net.DialTimeout("tcp", srv.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial stratum: %v", err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)

	send := func(v any) {
		b, _ := json.Marshal(v)
		b = append(b, '\n')
		_, _ = conn.Write(b)
	}
	send(map[string]any{"id": 1, "method": "mining.subscribe", "params": []any{"abuser"}})
	send(map[string]any{"id": 2, "method": "mining.authorize", "params": []any{"abuser", "x"}})

	// Send 3 malformed submits to trigger ban + disconnect.
	for i := 0; i < 3; i++ {
		send(map[string]any{"id": 10 + i, "method": "mining.submit", "params": []any{"abuser"}})
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, err := reader.ReadBytes('\n'); err != nil {
			break
		}
	}

	if !g.IsBanned(netip.MustParseAddr("127.0.0.1")) {
		t.Fatalf("expected 127.0.0.1 to be banned after 3 invalid strikes")
	}

	// Subsequent connection must be closed immediately by server.
	c2, err := net.DialTimeout("tcp", srv.Addr().String(), 2*time.Second)
	if err == nil {
		defer c2.Close()
		_ = c2.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 16)
		_, readErr := c2.Read(buf)
		if readErr == nil {
			t.Fatalf("expected banned IP connection to be closed immediately")
		}
	}
}
