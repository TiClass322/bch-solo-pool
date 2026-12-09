package stratum

import (
	"testing"
	"time"
)

func TestVarDiffAdjustment(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	vd := NewVarDiff(VarDiffConfig{
		InitialDiff:    10.0,
		MinDiff:        1.0,
		MaxDiff:        100.0,
		TargetInterval: 10 * time.Second,
		RetargetWindow: 4,
		Now:            t0,
	})

	// 4 fast shares in 4 seconds (avg 1s vs target 10s -> clamped to 4x = 40.0)
	var newDiff float64
	var changed bool
	for i := 1; i <= 4; i++ {
		newDiff, changed = vd.RecordShare(t0.Add(time.Duration(i) * time.Second))
	}
	if !changed || newDiff != 40.0 {
		t.Fatalf("expected fast-share retarget to 40.0, got diff=%v changed=%v", newDiff, changed)
	}

	// Single very slow share after 100s (> 4*targetInterval) triggers early retarget clamped to 0.25x = 10.0
	t1 := t0.Add(4 * time.Second)
	newDiff, changed = vd.RecordShare(t1.Add(100 * time.Second))
	if !changed || newDiff != 10.0 {
		t.Fatalf("expected slow-share retarget to 10.0, got diff=%v changed=%v", newDiff, changed)
	}

	// Clamping to MinDiff
	t2 := t1.Add(100 * time.Second)
	for round := 0; round < 4; round++ {
		t2 = t2.Add(100 * time.Second)
		newDiff, _ = vd.RecordShare(t2)
	}
	if vd.Current() < 1.0 {
		t.Fatalf("expected diff clamped >= MinDiff (1.0), got %v", vd.Current())
	}
}
