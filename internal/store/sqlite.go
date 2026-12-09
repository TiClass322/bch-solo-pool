package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/stratum"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

// BlockRecord represents a persisted solo block discovery.
type BlockRecord struct {
	ID             int64     `json:"id"`
	Height         int64     `json:"height"`
	Hash           string    `json:"hash"`
	RewardSatoshis int64     `json:"reward_satoshis"`
	Worker         string    `json:"worker"`
	Difficulty     float64   `json:"difficulty"`
	Status         string    `json:"status"`
	FoundAt        time.Time `json:"found_at"`
}

// WorkerStats holds cumulative per-worker statistics.
type WorkerStats struct {
	Name          string    `json:"name"`
	FirstSeen     time.Time `json:"first_seen"`
	LastSeen      time.Time `json:"last_seen"`
	BestShare     float64   `json:"best_share"`
	TotalAccepted int64     `json:"total_accepted"`
	TotalRejected int64     `json:"total_rejected"`
	TotalStale    int64     `json:"total_stale"`
	TotalDup      int64     `json:"total_dup"`
}

// HashrateBucket represents a 1-minute aggregated telemetry bucket.
type HashrateBucket struct {
	BucketTS       int64   `json:"bucket_ts"`
	DiffSum        float64 `json:"diff_sum"`
	SharesAccepted int64   `json:"shares_accepted"`
	SharesRejected int64   `json:"shares_rejected"`
	SharesStale    int64   `json:"shares_stale"`
	SharesDup      int64   `json:"shares_dup"`
}

// PoolSnapshot summarizes current and persisted pool state.
type PoolSnapshot struct {
	Hashrate1m      float64       `json:"hashrate_1m_hs"`
	Hashrate5m      float64       `json:"hashrate_5m_hs"`
	Hashrate1h      float64       `json:"hashrate_1h_hs"`
	Hashrate24h     float64       `json:"hashrate_24h_hs"`
	BestShare       float64       `json:"best_share"`
	BestShareWorker string        `json:"best_share_worker"`
	TotalAccepted   int64         `json:"total_accepted"`
	TotalRejected   int64         `json:"total_rejected"`
	TotalStale      int64         `json:"total_stale"`
	TotalDup        int64         `json:"total_dup"`
	BlocksFound     int64         `json:"blocks_found"`
	Workers         []WorkerStats `json:"workers"`
}

// Store persists shares, worker telemetry, blocks, and best-share records in pure-Go SQLite (WAL).
type Store struct {
	db *sql.DB
	rb *RingBuffer

	mu              sync.RWMutex
	bestShare       float64
	bestShareWorker string
}

// Open opens (or initializes) a SQLite store at path (use ":memory:" for in-memory tests).
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("sqlite path must not be empty")
	}

	dsn := buildDSN(path)
	if path != ":memory:" {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create sqlite parent dir: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite handles concurrent goroutines cleanly when serialized to a single writer connection.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init sqlite schema: %w", err)
	}

	st := &Store{
		db: db,
		rb: NewRingBuffer(),
	}
	if err := st.hydrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("hydrate store: %w", err)
	}
	return st, nil
}

// Close closes the underlying SQLite database connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func buildDSN(path string) string {
	if path == ":memory:" {
		return "file::memory:?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	}
	slash := filepath.ToSlash(path)
	escaped := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(slash)
	return fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)", escaped)
}

func (s *Store) hydrate(ctx context.Context) error {
	if val, err := s.getKV(ctx, "best_share"); err == nil && val != "" {
		if parsed, parseErr := strconv.ParseFloat(val, 64); parseErr == nil {
			s.bestShare = parsed
		}
	}
	if worker, err := s.getKV(ctx, "best_share_worker"); err == nil {
		s.bestShareWorker = worker
	}

	since := time.Now().Add(-24 * time.Hour)
	buckets, err := s.HistoryBuckets(ctx, since)
	if err != nil {
		return err
	}
	s.rb.PreloadMinuteBuckets(buckets)
	return nil
}

func (s *Store) getKV(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv_state WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// RecordShare persists a share event (and any discovered block) and updates the in-memory ring buffer.
// Returns true if this accepted share set a new all-time Best Share record.
func (s *Store) RecordShare(ctx context.Context, ev stratum.ShareEvent) (bool, error) {
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	unixSec := ts.Unix()
	bucketTS := (unixSec / 60) * 60

	worker := strings.TrimSpace(ev.Worker)
	if worker == "" {
		worker = "anonymous"
	}

	var accInc, rejInc, staleInc, dupInc int64
	var diffInc float64
	var bestCandidate float64

	switch ev.Status {
	case stratum.ShareAccepted:
		accInc = 1
		if ev.WorkerDiff > 0 {
			diffInc = ev.WorkerDiff
		}
		if ev.ShareDiff > 0 {
			bestCandidate = ev.ShareDiff
		}
	case stratum.ShareStale:
		staleInc = 1
	case stratum.ShareDuplicate:
		dupInc = 1
	default:
		rejInc = 1
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workers (name, first_seen, last_seen, best_share, total_accepted, total_rejected, total_stale, total_dup)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			last_seen = MAX(workers.last_seen, excluded.last_seen),
			best_share = MAX(workers.best_share, excluded.best_share),
			total_accepted = workers.total_accepted + excluded.total_accepted,
			total_rejected = workers.total_rejected + excluded.total_rejected,
			total_stale = workers.total_stale + excluded.total_stale,
			total_dup = workers.total_dup + excluded.total_dup
	`, worker, unixSec, unixSec, bestCandidate, accInc, rejInc, staleInc, dupInc)
	if err != nil {
		return false, fmt.Errorf("upsert worker: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO hashrate_buckets (bucket_ts, diff_sum, shares_accepted, shares_rejected, shares_stale, shares_dup)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(bucket_ts) DO UPDATE SET
			diff_sum = hashrate_buckets.diff_sum + excluded.diff_sum,
			shares_accepted = hashrate_buckets.shares_accepted + excluded.shares_accepted,
			shares_rejected = hashrate_buckets.shares_rejected + excluded.shares_rejected,
			shares_stale = hashrate_buckets.shares_stale + excluded.shares_stale,
			shares_dup = hashrate_buckets.shares_dup + excluded.shares_dup
	`, bucketTS, diffInc, accInc, rejInc, staleInc, dupInc)
	if err != nil {
		return false, fmt.Errorf("upsert hashrate bucket: %w", err)
	}

	newBest := false
	if ev.Status == stratum.ShareAccepted && ev.ShareDiff > s.bestShare {
		newBest = true
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO kv_state (key, value) VALUES ('best_share', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, strconv.FormatFloat(ev.ShareDiff, 'g', -1, 64)); err != nil {
			return false, fmt.Errorf("upsert best_share: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO kv_state (key, value) VALUES ('best_share_worker', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, worker); err != nil {
			return false, fmt.Errorf("upsert best_share_worker: %w", err)
		}
	}

	if ev.IsBlock && ev.BlockHash != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO blocks (height, hash, reward_satoshis, worker, difficulty, status, found_at)
			VALUES (?, ?, ?, ?, ?, 'submitted', ?)
		`, ev.BlockHeight, ev.BlockHash, ev.RewardSatoshis, worker, ev.NetworkDiff, unixSec); err != nil {
			return false, fmt.Errorf("insert block: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit share tx: %w", err)
	}

	if newBest {
		s.bestShare = ev.ShareDiff
		s.bestShareWorker = worker
	}
	s.rb.Add(ts, ev.Status == stratum.ShareAccepted, ev.WorkerDiff)
	return newBest, nil
}

// Snapshot returns current sliding-window hashrates alongside persisted worker and block totals.
func (s *Store) Snapshot(ctx context.Context, now time.Time) (PoolSnapshot, error) {
	if now.IsZero() {
		now = time.Now()
	}

	s.mu.RLock()
	best := s.bestShare
	bestWorker := s.bestShareWorker
	s.mu.RUnlock()

	snap := PoolSnapshot{
		Hashrate1m:      s.rb.HashrateHS(now, time.Minute),
		Hashrate5m:      s.rb.HashrateHS(now, 5*time.Minute),
		Hashrate1h:      s.rb.HashrateHS(now, time.Hour),
		Hashrate24h:     s.rb.HashrateHS(now, 24*time.Hour),
		BestShare:       best,
		BestShareWorker: bestWorker,
	}

	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM blocks`).Scan(&snap.BlocksFound); err != nil {
		return PoolSnapshot{}, fmt.Errorf("count blocks: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT name, first_seen, last_seen, best_share, total_accepted, total_rejected, total_stale, total_dup
		FROM workers
		ORDER BY last_seen DESC, name ASC
	`)
	if err != nil {
		return PoolSnapshot{}, fmt.Errorf("query workers: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var w WorkerStats
		var firstSec, lastSec int64
		if err := rows.Scan(&w.Name, &firstSec, &lastSec, &w.BestShare, &w.TotalAccepted, &w.TotalRejected, &w.TotalStale, &w.TotalDup); err != nil {
			return PoolSnapshot{}, fmt.Errorf("scan worker: %w", err)
		}
		w.FirstSeen = time.Unix(firstSec, 0).UTC()
		w.LastSeen = time.Unix(lastSec, 0).UTC()
		snap.TotalAccepted += w.TotalAccepted
		snap.TotalRejected += w.TotalRejected
		snap.TotalStale += w.TotalStale
		snap.TotalDup += w.TotalDup
		snap.Workers = append(snap.Workers, w)
	}
	if err := rows.Err(); err != nil {
		return PoolSnapshot{}, err
	}
	return snap, nil
}

// RecentBlocks returns up to limit most recently found blocks.
func (s *Store) RecentBlocks(ctx context.Context, limit int) ([]BlockRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, height, hash, reward_satoshis, worker, difficulty, status, found_at
		FROM blocks
		ORDER BY found_at DESC, id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("query blocks: %w", err)
	}
	defer rows.Close()

	var out []BlockRecord
	for rows.Next() {
		var b BlockRecord
		var foundSec int64
		if err := rows.Scan(&b.ID, &b.Height, &b.Hash, &b.RewardSatoshis, &b.Worker, &b.Difficulty, &b.Status, &foundSec); err != nil {
			return nil, fmt.Errorf("scan block: %w", err)
		}
		b.FoundAt = time.Unix(foundSec, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// HistoryBuckets returns 1-minute aggregated hashrate buckets from since onward.
func (s *Store) HistoryBuckets(ctx context.Context, since time.Time) ([]HashrateBucket, error) {
	sinceTS := (since.Unix() / 60) * 60
	rows, err := s.db.QueryContext(ctx, `
		SELECT bucket_ts, diff_sum, shares_accepted, shares_rejected, shares_stale, shares_dup
		FROM hashrate_buckets
		WHERE bucket_ts >= ?
		ORDER BY bucket_ts ASC
	`, sinceTS)
	if err != nil {
		return nil, fmt.Errorf("query history buckets: %w", err)
	}
	defer rows.Close()

	var out []HashrateBucket
	for rows.Next() {
		var b HashrateBucket
		if err := rows.Scan(&b.BucketTS, &b.DiffSum, &b.SharesAccepted, &b.SharesRejected, &b.SharesStale, &b.SharesDup); err != nil {
			return nil, fmt.Errorf("scan history bucket: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
