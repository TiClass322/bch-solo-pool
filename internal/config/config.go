package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

const DefaultDemoPayoutAddress = "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59"

// Config holds runtime settings for bch-solo-pool.
type Config struct {
	Demo               bool
	Network            bch.Network
	PayoutAddress      string
	PayoutScriptPubKey []byte

	StratumListen string
	WebListen     string
	MetricsListen string

	RPCURL       string
	RPCUser      string
	RPCPass      string
	ZMQHashBlock string

	SQLitePath       string
	CoinbaseTag      string
	InitialDiff      float64
	MaxConnsPerIP    int
	SubmitRatePerSec float64
	AllowCIDRs       []netip.Prefix
	PprofListen      string

	TelegramBotToken string
	TelegramChatID   string
}

// LoadFromEnvAndFlags loads configuration from environment variables, applies CLI flag
// overrides, and validates all invariants (failing fast on invalid network, address, or limits).
func LoadFromEnvAndFlags(args []string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}

	cfg := Config{
		StratumListen:    envOrDefault(getenv, "STRATUM_LISTEN", "0.0.0.0:3333"),
		WebListen:        envOrDefault(getenv, "WEB_LISTEN", "127.0.0.1:8080"),
		MetricsListen:    envOrDefault(getenv, "METRICS_LISTEN", "127.0.0.1:9090"),
		RPCURL:           strings.TrimSpace(getenv("BCHN_RPC_URL")),
		RPCUser:          getenv("BCHN_RPC_USER"),
		RPCPass:          getenv("BCHN_RPC_PASS"),
		ZMQHashBlock:     strings.TrimSpace(getenv("BCHN_ZMQ_HASHBLOCK")),
		SQLitePath:       envOrDefault(getenv, "SQLITE_PATH", "./bch-solo-pool.db"),
		CoinbaseTag:      envOrDefault(getenv, "COINBASE_TAG", "/bch-solo-pool/"),
		InitialDiff:      1,
		MaxConnsPerIP:    16,
		SubmitRatePerSec: 10.0,
		PprofListen:      strings.TrimSpace(getenv("PPROF_LISTEN")),
		PayoutAddress:    strings.TrimSpace(getenv("PAYOUT_ADDRESS")),
		TelegramBotToken: strings.TrimSpace(getenv("TELEGRAM_BOT_TOKEN")),
		TelegramChatID:   strings.TrimSpace(getenv("TELEGRAM_CHAT_ID")),
	}

	rawNet := strings.TrimSpace(getenv("BCH_NETWORK"))

	if rawDiff := strings.TrimSpace(getenv("INITIAL_DIFF")); rawDiff != "" {
		v, err := strconv.ParseFloat(rawDiff, 64)
		if err != nil {
			return Config{}, fmt.Errorf("invalid INITIAL_DIFF %q: %w", rawDiff, err)
		}
		cfg.InitialDiff = v
	}
	if rawMaxConns := strings.TrimSpace(getenv("MAX_CONNS_PER_IP")); rawMaxConns != "" {
		v, err := strconv.Atoi(rawMaxConns)
		if err != nil {
			return Config{}, fmt.Errorf("invalid MAX_CONNS_PER_IP %q: %w", rawMaxConns, err)
		}
		cfg.MaxConnsPerIP = v
	}
	if rawRate := strings.TrimSpace(getenv("SUBMIT_RATE_PER_SEC")); rawRate != "" {
		v, err := strconv.ParseFloat(rawRate, 64)
		if err != nil {
			return Config{}, fmt.Errorf("invalid SUBMIT_RATE_PER_SEC %q: %w", rawRate, err)
		}
		cfg.SubmitRatePerSec = v
	}

	rawCIDRs := strings.TrimSpace(getenv("ALLOW_CIDRS"))

	fs := flag.NewFlagSet("bch-solo-pool", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	fs.BoolVar(&cfg.Demo, "demo", false, "run with built-in mock BCH node")
	fs.StringVar(&rawNet, "network", rawNet, "BCH network (mainnet|testnet4|chipnet|regtest)")
	fs.StringVar(&cfg.PayoutAddress, "payout", cfg.PayoutAddress, "BCH payout address")
	fs.StringVar(&cfg.StratumListen, "stratum", cfg.StratumListen, "Stratum TCP listen address")
	fs.StringVar(&cfg.WebListen, "web", cfg.WebListen, "HTTP dashboard listen address")
	fs.StringVar(&cfg.MetricsListen, "metrics", cfg.MetricsListen, "Prometheus metrics listen address")
	fs.StringVar(&cfg.RPCURL, "rpc-url", cfg.RPCURL, "BCHN JSON-RPC URL")
	fs.StringVar(&cfg.RPCUser, "rpc-user", cfg.RPCUser, "BCHN JSON-RPC user")
	fs.StringVar(&cfg.RPCPass, "rpc-pass", cfg.RPCPass, "BCHN JSON-RPC password")
	fs.StringVar(&cfg.ZMQHashBlock, "zmq", cfg.ZMQHashBlock, "BCHN ZMQ hashblock endpoint")
	fs.StringVar(&cfg.SQLitePath, "sqlite", cfg.SQLitePath, "SQLite database path")
	fs.StringVar(&cfg.CoinbaseTag, "tag", cfg.CoinbaseTag, "coinbase scriptSig tag")
	fs.Float64Var(&cfg.InitialDiff, "diff", cfg.InitialDiff, "initial share difficulty")
	fs.IntVar(&cfg.MaxConnsPerIP, "max-conns", cfg.MaxConnsPerIP, "max concurrent Stratum connections per IP")
	fs.Float64Var(&cfg.SubmitRatePerSec, "submit-rate", cfg.SubmitRatePerSec, "max Stratum mining.submit requests/sec per IP")
	fs.StringVar(&rawCIDRs, "allow-cidrs", rawCIDRs, "comma-separated CIDR allowlist")
	fs.StringVar(&cfg.PprofListen, "pprof", cfg.PprofListen, "optional isolated pprof HTTP listen address (e.g. 127.0.0.1:6060)")

	if err := fs.Parse(args); err != nil {
		return Config{}, fmt.Errorf("parse flags: %w", err)
	}

	if cfg.Demo {
		if rawNet == "" {
			rawNet = string(bch.NetworkRegtest)
		}
		if strings.TrimSpace(cfg.PayoutAddress) == "" {
			cfg.PayoutAddress = DefaultDemoPayoutAddress
		}
	} else if rawNet == "" {
		rawNet = string(bch.NetworkMainnet)
	}

	netVal, err := bch.ParseNetwork(rawNet)
	if err != nil {
		return Config{}, err
	}
	cfg.Network = netVal

	if strings.TrimSpace(cfg.PayoutAddress) == "" {
		return Config{}, errors.New("PAYOUT_ADDRESS (--payout) is required")
	}
	if !cfg.Demo && strings.TrimSpace(cfg.RPCURL) == "" {
		return Config{}, errors.New("BCHN_RPC_URL (--rpc-url) is required when not running in --demo mode")
	}

	spk, err := bch.DecodeAddressToScriptPubKey(cfg.PayoutAddress, cfg.Network)
	if err != nil {
		return Config{}, fmt.Errorf("invalid payout address for %s: %w", cfg.Network, err)
	}
	cfg.PayoutScriptPubKey = spk

	if len(cfg.CoinbaseTag) > 32 {
		return Config{}, fmt.Errorf("coinbase tag length %d exceeds max 32 bytes", len(cfg.CoinbaseTag))
	}
	if cfg.MaxConnsPerIP < 1 {
		return Config{}, fmt.Errorf("max-conns must be >= 1, got %d", cfg.MaxConnsPerIP)
	}
	if cfg.SubmitRatePerSec <= 0 {
		return Config{}, fmt.Errorf("submit-rate must be > 0, got %v", cfg.SubmitRatePerSec)
	}
	if cfg.InitialDiff <= 0 {
		return Config{}, fmt.Errorf("initial difficulty must be > 0, got %v", cfg.InitialDiff)
	}

	cidrs, err := parseCIDRs(rawCIDRs)
	if err != nil {
		return Config{}, err
	}
	cfg.AllowCIDRs = cidrs

	return cfg, nil
}

// RedactedString returns a human-readable summary with all credentials masked.
func (c Config) RedactedString() string {
	mask := func(s string) string {
		if s == "" {
			return "(unset)"
		}
		return "[REDACTED]"
	}
	return fmt.Sprintf(
		"demo=%v network=%s payout=%s stratum=%s web=%s metrics=%s pprof=%s rpc_url=%s rpc_user=%s rpc_pass=%s zmq=%s sqlite=%s tag=%q diff=%g max_conns=%d submit_rate=%g allow_cidrs=%d tg_token=%s tg_chat=%s",
		c.Demo,
		c.Network,
		c.PayoutAddress,
		c.StratumListen,
		c.WebListen,
		c.MetricsListen,
		c.PprofListen,
		c.RPCURL,
		mask(c.RPCUser),
		mask(c.RPCPass),
		c.ZMQHashBlock,
		c.SQLitePath,
		c.CoinbaseTag,
		c.InitialDiff,
		c.MaxConnsPerIP,
		c.SubmitRatePerSec,
		len(c.AllowCIDRs),
		mask(c.TelegramBotToken),
		c.TelegramChatID,
	)
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseCIDRs(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(p)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q in ALLOW_CIDRS: %w", p, err)
		}
		out = append(out, pfx)
	}
	return out, nil
}
