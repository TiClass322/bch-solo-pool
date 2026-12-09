package guard

import (
	"errors"
	"net/netip"
	"sync"
	"time"
)

var (
	// ErrIPNotAllowed is returned when an IP is outside the configured CIDR allowlist.
	ErrIPNotAllowed = errors.New("IP address not in allowlist")
	// ErrIPBanned is returned when an IP is temporarily banned due to invalid/abusive traffic.
	ErrIPBanned = errors.New("IP address temporarily banned")
	// ErrTooManyConnections is returned when an IP reaches MaxConnsPerIP.
	ErrTooManyConnections = errors.New("too many concurrent connections from IP")
)

// Config configures per-IP anti-flood protections for the Stratum TCP listener.
type Config struct {
	MaxConnsPerIP    int
	SubmitRatePerSec float64
	SubmitBurst      float64
	InvalidLimit     int
	InvalidWindow    time.Duration
	BanDuration      time.Duration
	AllowCIDRs       []netip.Prefix
	Clock            func() time.Time
}

type ipState struct {
	activeConns int
	tokens      float64
	lastRefill  time.Time
	invalidCnt  int
	windowStart time.Time
	bannedUntil time.Time
	lastSeen    time.Time
}

// Guard implements stratum.ConnGuard with CIDR allowlisting, per-IP connection limits,
// Token Bucket submit rate limiting, and strike-based temporary IP bans.
type Guard struct {
	cfg Config
	now func() time.Time

	mu        sync.Mutex
	ips       map[netip.Addr]*ipState
	totalBans uint64
}

// New creates a Guard with safe defaults for any unset fields.
func New(cfg Config) *Guard {
	if cfg.MaxConnsPerIP <= 0 {
		cfg.MaxConnsPerIP = 16
	}
	if cfg.SubmitRatePerSec <= 0 {
		cfg.SubmitRatePerSec = 10.0
	}
	if cfg.SubmitBurst <= 0 {
		cfg.SubmitBurst = 30.0
	}
	if cfg.InvalidLimit <= 0 {
		cfg.InvalidLimit = 20
	}
	if cfg.InvalidWindow <= 0 {
		cfg.InvalidWindow = time.Minute
	}
	if cfg.BanDuration <= 0 {
		cfg.BanDuration = 15 * time.Minute
	}
	clk := cfg.Clock
	if clk == nil {
		clk = time.Now
	}

	cidrs := make([]netip.Prefix, len(cfg.AllowCIDRs))
	copy(cidrs, cfg.AllowCIDRs)
	cfg.AllowCIDRs = cidrs

	return &Guard{
		cfg: cfg,
		now: clk,
		ips: make(map[netip.Addr]*ipState),
	}
}

// AllowConnect validates CIDR allowlist, ban status, and per-IP connection quota.
func (g *Guard) AllowConnect(ip netip.Addr) error {
	addr := ip.Unmap()
	if !g.isCIDRAllowed(addr) {
		return ErrIPNotAllowed
	}

	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()

	st := g.getOrCreateLocked(addr, now)
	st.lastSeen = now
	if !st.bannedUntil.IsZero() && now.Before(st.bannedUntil) {
		return ErrIPBanned
	}
	if st.activeConns >= g.cfg.MaxConnsPerIP {
		return ErrTooManyConnections
	}
	st.activeConns++
	return nil
}

// ReleaseConnect decrements the active connection count for an IP.
func (g *Guard) ReleaseConnect(ip netip.Addr) {
	addr := ip.Unmap()
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()

	if st, ok := g.ips[addr]; ok {
		if st.activeConns > 0 {
			st.activeConns--
		}
		st.lastSeen = now
	}
}

// AllowSubmit enforces per-IP Token Bucket rate limiting for mining.submit calls.
func (g *Guard) AllowSubmit(ip netip.Addr) bool {
	addr := ip.Unmap()
	if !g.isCIDRAllowed(addr) {
		return false
	}

	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()

	st := g.getOrCreateLocked(addr, now)
	st.lastSeen = now
	if !st.bannedUntil.IsZero() && now.Before(st.bannedUntil) {
		return false
	}

	elapsed := now.Sub(st.lastRefill).Seconds()
	if elapsed > 0 {
		st.tokens += elapsed * g.cfg.SubmitRatePerSec
		if st.tokens > g.cfg.SubmitBurst {
			st.tokens = g.cfg.SubmitBurst
		}
		st.lastRefill = now
	}

	if st.tokens < 1.0 {
		return false
	}
	st.tokens -= 1.0
	return true
}

// RecordInvalid increments invalid-strike tracking and returns true if the IP is now banned.
func (g *Guard) RecordInvalid(ip netip.Addr) bool {
	addr := ip.Unmap()
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()

	st := g.getOrCreateLocked(addr, now)
	st.lastSeen = now

	if !st.bannedUntil.IsZero() && now.Before(st.bannedUntil) {
		return true
	}

	if st.windowStart.IsZero() || now.Sub(st.windowStart) > g.cfg.InvalidWindow {
		st.windowStart = now
		st.invalidCnt = 0
	}
	st.invalidCnt++
	if st.invalidCnt >= g.cfg.InvalidLimit {
		st.bannedUntil = now.Add(g.cfg.BanDuration)
		st.invalidCnt = 0
		g.totalBans++
		return true
	}
	return false
}

// IsBanned reports whether the IP currently has an active temporary ban.
func (g *Guard) IsBanned(ip netip.Addr) bool {
	addr := ip.Unmap()
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()

	st, ok := g.ips[addr]
	return ok && !st.bannedUntil.IsZero() && now.Before(st.bannedUntil)
}

// BannedCount returns the number of currently banned IPs.
func (g *Guard) BannedCount() int {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()

	count := 0
	for _, st := range g.ips {
		if !st.bannedUntil.IsZero() && now.Before(st.bannedUntil) {
			count++
		}
	}
	return count
}

// TotalBans returns the cumulative number of temporary bans issued.
func (g *Guard) TotalBans() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.totalBans
}

// ActiveConnections returns the total active TCP connections tracked across all IPs.
func (g *Guard) ActiveConnections() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	total := 0
	for _, st := range g.ips {
		total += st.activeConns
	}
	return total
}

// Cleanup evicts idle IP state entries with zero active connections and expired bans.
func (g *Guard) Cleanup(idleTTL time.Duration) int {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()

	removed := 0
	for addr, st := range g.ips {
		if st.activeConns > 0 {
			continue
		}
		if !st.bannedUntil.IsZero() && now.Before(st.bannedUntil) {
			continue
		}
		if now.Sub(st.lastSeen) >= idleTTL {
			delete(g.ips, addr)
			removed++
		}
	}
	return removed
}

func (g *Guard) isCIDRAllowed(addr netip.Addr) bool {
	if len(g.cfg.AllowCIDRs) == 0 {
		return true
	}
	for _, pfx := range g.cfg.AllowCIDRs {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func (g *Guard) getOrCreateLocked(addr netip.Addr, now time.Time) *ipState {
	st, ok := g.ips[addr]
	if !ok {
		st = &ipState{
			tokens:     g.cfg.SubmitBurst,
			lastRefill: now,
			lastSeen:   now,
		}
		g.ips[addr] = st
	}
	return st
}
