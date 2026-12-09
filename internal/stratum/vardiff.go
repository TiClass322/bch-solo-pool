package stratum

import (
	"math"
	"time"
)

// VarDiff adjusts a miner session's share difficulty to maintain a steady share cadence.
type VarDiff struct {
	current        float64
	minDiff        float64
	maxDiff        float64
	targetInterval time.Duration
	retargetWindow int

	windowStart time.Time
	shareCount  int
}

// VarDiffConfig configures per-session variable difficulty behavior.
type VarDiffConfig struct {
	InitialDiff    float64
	MinDiff        float64
	MaxDiff        float64
	TargetInterval time.Duration
	RetargetWindow int
	Now            time.Time
}

// NewVarDiff creates a VarDiff tracker clamped to [MinDiff, MaxDiff].
func NewVarDiff(cfg VarDiffConfig) *VarDiff {
	if cfg.MinDiff <= 0 {
		cfg.MinDiff = 1e-12
	}
	if cfg.MaxDiff <= 0 || cfg.MaxDiff < cfg.MinDiff {
		cfg.MaxDiff = 1e12
	}
	initDiff := cfg.InitialDiff
	if initDiff < cfg.MinDiff {
		initDiff = cfg.MinDiff
	}
	if initDiff > cfg.MaxDiff {
		initDiff = cfg.MaxDiff
	}
	if cfg.TargetInterval <= 0 {
		cfg.TargetInterval = 10 * time.Second
	}
	if cfg.RetargetWindow <= 0 {
		cfg.RetargetWindow = 6
	}
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	return &VarDiff{
		current:        initDiff,
		minDiff:        cfg.MinDiff,
		maxDiff:        cfg.MaxDiff,
		targetInterval: cfg.TargetInterval,
		retargetWindow: cfg.RetargetWindow,
		windowStart:    now,
	}
}

// Current returns the active difficulty.
func (v *VarDiff) Current() float64 {
	return v.current
}

// RecordShare updates share timing and returns (newDiff, true) if difficulty should change.
func (v *VarDiff) RecordShare(now time.Time) (float64, bool) {
	return v.RecordShareCapped(now, 0)
}

// RecordShareCapped updates share timing and clamps the resulting difficulty to capDiff when capDiff > 0.
func (v *VarDiff) RecordShareCapped(now time.Time, capDiff float64) (float64, bool) {
	if now.IsZero() {
		now = time.Now()
	}
	effMax := v.maxDiff
	if capDiff > 0 && capDiff < effMax {
		effMax = capDiff
	}
	effMin := v.minDiff
	if effMax < effMin {
		effMin = effMax
	}

	v.shareCount++
	elapsed := now.Sub(v.windowStart)

	if v.shareCount < v.retargetWindow && elapsed < v.targetInterval*4 {
		if v.current > effMax {
			v.current = effMax
			return effMax, true
		}
		return v.current, false
	}
	if elapsed <= 0 {
		elapsed = time.Millisecond
	}

	avg := elapsed.Seconds() / float64(v.shareCount)
	factor := v.targetInterval.Seconds() / avg
	if factor > 4.0 {
		factor = 4.0
	}
	if factor < 0.25 {
		factor = 0.25
	}

	// Reset window regardless of whether hysteresis suppresses a tiny change.
	v.windowStart = now
	v.shareCount = 0

	// Hysteresis avoids constant minor mining.set_difficulty updates unless exceeding effMax.
	if factor < 1.35 && factor > 0.70 && v.current <= effMax {
		return v.current, false
	}

	next := clampFloat(roundNiceDiff(v.current*factor), effMin, effMax)
	if math.Abs(next-v.current)/v.current < 0.05 && v.current <= effMax {
		return v.current, false
	}
	v.current = next
	return next, true
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func roundNiceDiff(v float64) float64 {
	if v >= 10 {
		return math.Round(v*100) / 100
	}
	if v >= 1 {
		return math.Round(v*1000) / 1000
	}
	if v >= 0.001 {
		return math.Round(v*1e6) / 1e6
	}
	return v
}
