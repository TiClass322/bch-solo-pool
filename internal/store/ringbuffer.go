package store

import (
	"math"
	"sync"
	"time"
)

const (
	secWindowSlots = 300  // 5 minutes of 1-second buckets
	minWindowSlots = 1440 // 24 hours of 1-minute buckets
)

type rbSlot struct {
	bucketKey int64
	diffSum   float64
}

// RingBuffer maintains sliding-window difficulty sums for fast effective hashrate calculations.
type RingBuffer struct {
	mu       sync.RWMutex
	secSlots [secWindowSlots]rbSlot
	minSlots [minWindowSlots]rbSlot
}

// NewRingBuffer creates an empty sliding-window RingBuffer.
func NewRingBuffer() *RingBuffer {
	return &RingBuffer{}
}

// Add records a share contribution into both 1-second and 1-minute ring slots.
// Effective pool hashrate uses the assigned workerDiff rather than raw shareDiff.
func (rb *RingBuffer) Add(ts time.Time, accepted bool, workerDiff float64) {
	if !accepted || workerDiff <= 0 {
		return
	}
	unixSec := ts.Unix()
	if unixSec < 0 {
		return
	}
	secIdx := unixSec % secWindowSlots
	minKey := unixSec / 60
	minIdx := minKey % minWindowSlots

	rb.mu.Lock()
	defer rb.mu.Unlock()

	if rb.secSlots[secIdx].bucketKey != unixSec {
		rb.secSlots[secIdx] = rbSlot{bucketKey: unixSec}
	}
	rb.secSlots[secIdx].diffSum += workerDiff

	if rb.minSlots[minIdx].bucketKey != minKey {
		rb.minSlots[minIdx] = rbSlot{bucketKey: minKey}
	}
	rb.minSlots[minIdx].diffSum += workerDiff
}

// PreloadMinuteBuckets hydrates 1-minute slots from persisted SQLite buckets on startup.
func (rb *RingBuffer) PreloadMinuteBuckets(buckets []HashrateBucket) {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	for _, b := range buckets {
		if b.DiffSum <= 0 || b.BucketTS < 0 {
			continue
		}
		minKey := b.BucketTS / 60
		minIdx := minKey % minWindowSlots
		if rb.minSlots[minIdx].bucketKey != minKey || rb.minSlots[minIdx].diffSum < b.DiffSum {
			rb.minSlots[minIdx] = rbSlot{
				bucketKey: minKey,
				diffSum:   b.DiffSum,
			}
		}
	}
}

// HashrateHS computes effective hashrate in H/s over the trailing window ending at now:
// H = (sum(workerDiff) * 2^32) / windowSeconds.
func (rb *RingBuffer) HashrateHS(now time.Time, window time.Duration) float64 {
	if window <= 0 {
		return 0
	}
	rb.mu.RLock()
	defer rb.mu.RUnlock()

	var diffSum float64
	if window <= secWindowSlots*time.Second {
		secs := int64(window.Seconds())
		if secs <= 0 {
			secs = 1
		}
		endSec := now.Unix()
		startSec := endSec - secs + 1
		for _, s := range rb.secSlots {
			if s.bucketKey >= startSec && s.bucketKey <= endSec {
				diffSum += s.diffSum
			}
		}
	} else {
		mins := int64(window.Minutes())
		if mins <= 0 {
			mins = 1
		}
		if mins > minWindowSlots {
			mins = minWindowSlots
		}
		endMin := now.Unix() / 60
		startMin := endMin - mins + 1
		for _, s := range rb.minSlots {
			if s.bucketKey >= startMin && s.bucketKey <= endMin {
				diffSum += s.diffSum
			}
		}
	}

	return (diffSum * math.Exp2(32)) / window.Seconds()
}
