package store

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/stratum"
)

func TestRingBufferHashrateFormula(t *testing.T) {
	rb := NewRingBuffer()
	now := time.Unix(1_765_000_020, 0).UTC()

	// Add 3 accepted shares within the last minute at WorkerDiff = 2.0 (total diffSum = 6.0)
	// plus 1 rejected share that must NOT affect effective hashrate.
	rb.Add(now.Add(-50*time.Second), true, 2.0)
	rb.Add(now.Add(-20*time.Second), true, 2.0)
	rb.Add(now, true, 2.0)
	rb.Add(now, false, 100.0)

	// Add an older share 3 minutes ago (outside 1m, inside 5m).
	rb.Add(now.Add(-3*time.Minute), true, 4.0)

	got1m := rb.HashrateHS(now, time.Minute)
	want1m := (6.0 * math.Exp2(32)) / 60.0
	if math.Abs(got1m-want1m)/want1m > 1e-9 {
		t.Fatalf("1m hashrate mismatch: got %v want %v", got1m, want1m)
	}

	got5m := rb.HashrateHS(now, 5*time.Minute)
	want5m := (10.0 * math.Exp2(32)) / 300.0
	if math.Abs(got5m-want5m)/want5m > 1e-9 {
		t.Fatalf("5m hashrate mismatch: got %v want %v", got5m, want5m)
	}

	// Verify effective hashrate uses WorkerDiff (not lucky ShareDiff).
	if got1m > want1m*1.001 {
		t.Fatalf("effective hashrate unexpectedly inflated")
	}
}

func TestStoreRestartPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pool.db")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Minute)

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open initial db: %v", err)
	}

	newBest, err := st.RecordShare(ctx, stratum.ShareEvent{
		Worker:         "rig-01",
		ShareDiff:      500.5,
		WorkerDiff:     2.0,
		NetworkDiff:    1000.0,
		Status:         stratum.ShareAccepted,
		BlockHeight:    501,
		RewardSatoshis: 312500000,
		Timestamp:      now.Add(-2 * time.Minute),
	})
	if err != nil || !newBest {
		t.Fatalf("RecordShare 1 failed: newBest=%v err=%v", newBest, err)
	}

	// Higher ShareDiff sets new best and discovers a block.
	newBest, err = st.RecordShare(ctx, stratum.ShareEvent{
		Worker:         "rig-02",
		ShareDiff:      5850000000.0,
		WorkerDiff:     4.0,
		NetworkDiff:    506000000000.0,
		Status:         stratum.ShareAccepted,
		IsBlock:        true,
		BlockHash:      "000000000019d6689c085ae165831e934ff763ae46a2a6c172b3f1b60a8ce26f",
		BlockHeight:    502,
		RewardSatoshis: 312500000,
		Timestamp:      now.Add(-1 * time.Minute),
	})
	if err != nil || !newBest {
		t.Fatalf("RecordShare 2 failed: newBest=%v err=%v", newBest, err)
	}

	// Record one stale and one duplicate share.
	if _, err := st.RecordShare(ctx, stratum.ShareEvent{Worker: "rig-01", Status: stratum.ShareStale, Timestamp: now}); err != nil {
		t.Fatalf("RecordShare stale: %v", err)
	}
	if _, err := st.RecordShare(ctx, stratum.ShareEvent{Worker: "rig-01", Status: stratum.ShareDuplicate, Timestamp: now}); err != nil {
		t.Fatalf("RecordShare dup: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close db: %v", err)
	}

	// Re-open database and verify full state survived restart.
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Re-open db: %v", err)
	}
	defer st2.Close()

	snap, err := st2.Snapshot(ctx, now)
	if err != nil {
		t.Fatalf("Snapshot after reopen: %v", err)
	}
	if snap.BestShare != 5850000000.0 || snap.BestShareWorker != "rig-02" {
		t.Fatalf("best share not persisted: %+v", snap)
	}
	if snap.BlocksFound != 1 || snap.TotalAccepted != 2 || snap.TotalStale != 1 || snap.TotalDup != 1 {
		t.Fatalf("unexpected totals after reopen: %+v", snap)
	}
	if snap.Hashrate1h <= 0 {
		t.Fatalf("expected hydrated Hashrate1h > 0 after restart, got %v", snap.Hashrate1h)
	}

	blocks, err := st2.RecentBlocks(ctx, 10)
	if err != nil || len(blocks) != 1 || blocks[0].Height != 502 || blocks[0].Status != "accepted" {
		t.Fatalf("unexpected RecentBlocks: %+v err=%v", blocks, err)
	}

	buckets, err := st2.HistoryBuckets(ctx, now.Add(-10*time.Minute))
	if err != nil || len(buckets) < 2 {
		t.Fatalf("expected >= 2 history buckets, got %d err=%v", len(buckets), err)
	}
}

func TestStoreSQLInjectionSafety(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory db: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	maliciousName := "rig'; DROP TABLE blocks; --"

	if _, err := st.RecordShare(ctx, stratum.ShareEvent{
		Worker:     maliciousName,
		ShareDiff:  10,
		WorkerDiff: 1,
		Status:     stratum.ShareAccepted,
		Timestamp:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordShare with SQL payload failed: %v", err)
	}

	snap, err := st.Snapshot(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("Snapshot failed (blocks table dropped?): %v", err)
	}
	if len(snap.Workers) != 1 || snap.Workers[0].Name != maliciousName {
		t.Fatalf("expected literal worker name stored safely, got %+v", snap.Workers)
	}
}

func TestStoreConcurrentAccessRace(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "race.db"))
	if err != nil {
		t.Fatalf("Open db: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				_, err := st.RecordShare(ctx, stratum.ShareEvent{
					Worker:     fmt.Sprintf("worker-%d", id),
					ShareDiff:  float64(i + 1),
					WorkerDiff: 1.0,
					Status:     stratum.ShareAccepted,
					Timestamp:  time.Now().UTC(),
				})
				if err != nil {
					t.Errorf("RecordShare error: %v", err)
					return
				}
				if i%5 == 0 {
					if _, err := st.Snapshot(ctx, time.Now().UTC()); err != nil {
						t.Errorf("Snapshot error: %v", err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
