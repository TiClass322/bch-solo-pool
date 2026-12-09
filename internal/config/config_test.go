package config

import (
	"errors"
	"flag"
	"strings"
	"testing"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

func mapEnv(m map[string]string) func(string) string {
	return func(k string) string {
		return m[k]
	}
}

func TestLoadFromEnvAndFlagOverrides(t *testing.T) {
	env := mapEnv(map[string]string{
		"BCH_NETWORK":        "mainnet",
		"PAYOUT_ADDRESS":     "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a",
		"BCHN_RPC_URL":       "http://127.0.0.1:8332",
		"BCHN_RPC_USER":      "alice",
		"BCHN_RPC_PASS":      "supersecret",
		"TELEGRAM_BOT_TOKEN": "12345:secret-tg-token",
		"TELEGRAM_CHAT_ID":   "99999",
		"INITIAL_DIFF":        "4.5",
		"MAX_CONNS_PER_IP":    "8",
		"SUBMIT_RATE_PER_SEC": "25.5",
		"PPROF_LISTEN":        "127.0.0.1:6060",
		"ALLOW_CIDRS":         "192.168.1.0/24, 10.0.0.0/8",
	})

	cfg, err := LoadFromEnvAndFlags([]string{"--stratum", "127.0.0.1:3334", "--diff", "2.0"}, env)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Network != bch.NetworkMainnet {
		t.Fatalf("network=%s, want mainnet", cfg.Network)
	}
	if cfg.StratumListen != "127.0.0.1:3334" {
		t.Fatalf("flag override failed, stratum=%s", cfg.StratumListen)
	}
	if cfg.InitialDiff != 2.0 {
		t.Fatalf("flag override failed, diff=%v", cfg.InitialDiff)
	}
	if cfg.MaxConnsPerIP != 8 {
		t.Fatalf("maxConns=%d, want 8", cfg.MaxConnsPerIP)
	}
	if cfg.SubmitRatePerSec != 25.5 {
		t.Fatalf("submitRate=%v, want 25.5", cfg.SubmitRatePerSec)
	}
	if cfg.PprofListen != "127.0.0.1:6060" {
		t.Fatalf("pprof=%s, want 127.0.0.1:6060", cfg.PprofListen)
	}
	if len(cfg.AllowCIDRs) != 2 {
		t.Fatalf("len(AllowCIDRs)=%d, want 2", len(cfg.AllowCIDRs))
	}
	if len(cfg.PayoutScriptPubKey) != 25 {
		t.Fatalf("expected 25-byte P2PKH scriptPubKey, got %d", len(cfg.PayoutScriptPubKey))
	}

	redacted := cfg.RedactedString()
	for _, secret := range []string{"alice", "supersecret", "12345:secret-tg-token"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("RedactedString leaked secret %q: %s", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in %s", redacted)
	}
}

func TestLoadDemoDefaults(t *testing.T) {
	cfg, err := LoadFromEnvAndFlags([]string{"--demo"}, mapEnv(nil))
	if err != nil {
		t.Fatalf("demo mode failed: %v", err)
	}
	if !cfg.Demo || cfg.Network != bch.NetworkRegtest {
		t.Fatalf("unexpected demo config: %+v", cfg)
	}
	if cfg.PayoutAddress != DefaultDemoPayoutAddress {
		t.Fatalf("demo payout=%s, want %s", cfg.PayoutAddress, DefaultDemoPayoutAddress)
	}
	if len(cfg.PayoutScriptPubKey) != 25 {
		t.Fatalf("expected decoded regtest scriptPubKey")
	}
}

func TestLoadValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{
			name: "missing payout in non-demo",
			env:  map[string]string{"BCH_NETWORK": "mainnet", "BCHN_RPC_URL": "http://127.0.0.1:8332"},
		},
		{
			name: "missing rpc url in non-demo",
			env:  map[string]string{"BCH_NETWORK": "mainnet", "PAYOUT_ADDRESS": "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"},
		},
		{
			name: "unsupported network",
			env:  map[string]string{"BCH_NETWORK": "btc", "PAYOUT_ADDRESS": "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a", "BCHN_RPC_URL": "http://127.0.0.1:8332"},
		},
		{
			name: "address network mismatch",
			env:  map[string]string{"BCH_NETWORK": "mainnet", "PAYOUT_ADDRESS": "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", "BCHN_RPC_URL": "http://127.0.0.1:8332"},
		},
		{
			name: "bad cashaddr checksum",
			args: []string{"--demo", "--payout", "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z50"},
		},
		{
			name: "tag over 32 bytes",
			args: []string{"--demo", "--tag", strings.Repeat("x", 33)},
		},
		{
			name: "max-conns zero",
			args: []string{"--demo", "--max-conns", "0"},
		},
		{
			name: "submit-rate zero",
			args: []string{"--demo", "--submit-rate", "0"},
		},
		{
			name: "initial diff zero",
			args: []string{"--demo", "--diff", "0"},
		},
		{
			name: "invalid CIDR",
			args: []string{"--demo", "--allow-cidrs", "not-a-cidr"},
		},
		{
			name: "NaN diff via env",
			env:  map[string]string{"BCH_NETWORK": "regtest", "PAYOUT_ADDRESS": DefaultDemoPayoutAddress, "BCHN_RPC_URL": "http://127.0.0.1:18443", "INITIAL_DIFF": "NaN"},
		},
		{
			name: "Inf submit-rate via env",
			env:  map[string]string{"BCH_NETWORK": "regtest", "PAYOUT_ADDRESS": DefaultDemoPayoutAddress, "BCHN_RPC_URL": "http://127.0.0.1:18443", "SUBMIT_RATE_PER_SEC": "+Inf"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadFromEnvAndFlags(tc.args, mapEnv(tc.env)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestHelpAndRPCURLRedaction(t *testing.T) {
	if _, err := LoadFromEnvAndFlags([]string{"--help"}, mapEnv(nil)); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp for --help, got %v", err)
	}
	if !strings.Contains(Usage(), "-payout") {
		t.Fatalf("expected Usage() to include -payout")
	}

	cfg, err := LoadFromEnvAndFlags([]string{
		"--network", "regtest",
		"--payout", DefaultDemoPayoutAddress,
		"--rpc-url", "http://rpcuser:supersecretpass@127.0.0.1:18443",
	}, mapEnv(nil))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	redacted := cfg.RedactedString()
	if strings.Contains(redacted, "supersecretpass") {
		t.Fatalf("RedactedString leaked password from RPC URL: %s", redacted)
	}
}

func TestAllowCIDRsSupportsBareIPs(t *testing.T) {
	cfg, err := LoadFromEnvAndFlags(
		[]string{"--demo", "--allow-cidrs", "203.0.113.45, 2001:db8::1, 192.168.1.0/24"},
		mapEnv(nil),
	)
	if err != nil {
		t.Fatalf("LoadFromEnvAndFlags failed for bare IPs in ALLOW_CIDRS: %v", err)
	}
	if len(cfg.AllowCIDRs) != 3 {
		t.Fatalf("expected 3 prefixes, got %d", len(cfg.AllowCIDRs))
	}
	if cfg.AllowCIDRs[0].String() != "203.0.113.45/32" {
		t.Fatalf("expected /32 prefix for bare IPv4, got %s", cfg.AllowCIDRs[0].String())
	}
	if cfg.AllowCIDRs[1].String() != "2001:db8::1/128" {
		t.Fatalf("expected /128 prefix for bare IPv6, got %s", cfg.AllowCIDRs[1].String())
	}
}
