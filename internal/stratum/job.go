package stratum

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
)

// Job represents an immutable mining work unit derived from a BCHN BlockTemplate,
// with concurrency-safe per-job share deduplication.
type Job struct {
	ID                string
	Height            int64
	CoinbaseValue     int64
	Version           uint32
	VersionHex        string
	PrevHashDisplay   string
	PrevBlockInternal [32]byte
	StratumPrevHash   string
	Bits              uint32
	NBitsHex          string
	Target            *big.Int
	NetworkDiff       float64
	MinTime           uint32
	CurTime           uint32
	NTimeHex          string
	Coinb1            []byte
	Coinb2            []byte
	Coinb1Hex         string
	Coinb2Hex         string
	MerkleBranches    [][32]byte
	MerkleBranchHex   []string
	RawTxs            [][]byte
	CleanJobs         bool
	CreatedAt         time.Time

	mu         sync.Mutex
	stale      bool
	seenShares map[string]struct{}
}

// IsStale reports whether this job belongs to a superseded chain tip.
func (j *Job) IsStale() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stale
}

func (j *Job) markStale() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stale = true
}

// MarkShareIfNew records a unique share tuple and returns false if it was already submitted.
func (j *Job) MarkShareIfNew(key string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.seenShares == nil {
		j.seenShares = make(map[string]struct{})
	}
	if _, exists := j.seenShares[key]; exists {
		return false
	}
	j.seenShares[key] = struct{}{}
	return true
}

// NotifyParams returns the Stratum v1 mining.notify params array.
func (j *Job) NotifyParams(forceClean bool) []any {
	return j.NotifyParamsWithClean(j.CleanJobs || forceClean)
}

// NotifyParamsWithClean returns the Stratum v1 mining.notify params array with an explicit clean_jobs flag.
func (j *Job) NotifyParamsWithClean(clean bool) []any {
	branches := j.MerkleBranchHex
	if branches == nil {
		branches = []string{}
	}
	return []any{
		j.ID,
		j.StratumPrevHash,
		j.Coinb1Hex,
		j.Coinb2Hex,
		branches,
		j.VersionHex,
		j.NBitsHex,
		j.NTimeHex,
		clean,
	}
}

// JobManagerConfig configures template polling and coinbase construction.
type JobManagerConfig struct {
	Node               rpc.NodeClient
	PayoutScriptPubKey []byte
	CoinbaseTag        string
	ExtraNonce1Size    int
	ExtraNonce2Size    int
	PollInterval       time.Duration
	MaxRetainedJobs    int
	Sink               EventSink
	Logger             *slog.Logger
}

// JobManager fetches BCHN block templates, converts them to Stratum jobs, and notifies subscribers.
type JobManager struct {
	node            rpc.NodeClient
	payoutSPK       []byte
	coinbaseTag     []byte
	extraNonce1Size int
	extraNonce2Size int
	pollInterval    time.Duration
	maxRetained     int
	sink            EventSink
	logger          *slog.Logger

	seq         atomic.Uint64
	zmqWakeCh   chan struct{}
	subscribers []func(*Job)

	mu         sync.RWMutex
	current    *Job
	jobsByID   map[string]*Job
	jobOrder   []string
	lastPrev   string
	longPollID string
}

// NewJobManager creates a JobManager ready to be initialized via Refresh and Run.
func NewJobManager(cfg JobManagerConfig) (*JobManager, error) {
	if cfg.Node == nil {
		return nil, fmt.Errorf("node client is required")
	}
	if len(cfg.PayoutScriptPubKey) == 0 {
		return nil, fmt.Errorf("payout scriptPubKey is required")
	}
	if cfg.ExtraNonce1Size <= 0 {
		cfg.ExtraNonce1Size = 4
	}
	if cfg.ExtraNonce2Size <= 0 {
		cfg.ExtraNonce2Size = 4
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 30 * time.Second
	}
	if cfg.MaxRetainedJobs <= 0 {
		cfg.MaxRetainedJobs = 8
	}
	sink := cfg.Sink
	if sink == nil {
		sink = NopSink{}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	spkCopy := make([]byte, len(cfg.PayoutScriptPubKey))
	copy(spkCopy, cfg.PayoutScriptPubKey)

	return &JobManager{
		node:            cfg.Node,
		payoutSPK:       spkCopy,
		coinbaseTag:     []byte(cfg.CoinbaseTag),
		extraNonce1Size: cfg.ExtraNonce1Size,
		extraNonce2Size: cfg.ExtraNonce2Size,
		pollInterval:    cfg.PollInterval,
		maxRetained:     cfg.MaxRetainedJobs,
		sink:            sink,
		logger:          logger,
		zmqWakeCh:       make(chan struct{}, 1),
		jobsByID:        make(map[string]*Job),
	}, nil
}

// Subscribe registers a callback invoked whenever a new job is activated.
func (jm *JobManager) Subscribe(fn func(*Job)) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	jm.subscribers = append(jm.subscribers, fn)
}

// Current returns the active mining job, or nil before the first template arrives.
func (jm *JobManager) Current() *Job {
	jm.mu.RLock()
	defer jm.mu.RUnlock()
	return jm.current
}

// Get returns a retained job by ID.
func (jm *JobManager) Get(id string) (*Job, bool) {
	jm.mu.RLock()
	defer jm.mu.RUnlock()
	j, ok := jm.jobsByID[id]
	return j, ok
}

// NotifyNewBlock wakes the template loop immediately (for example from a ZMQ hashblock event).
func (jm *JobManager) NotifyNewBlock() {
	select {
	case jm.zmqWakeCh <- struct{}{}:
	default:
	}
}

// Refresh fetches a fresh block template from the node immediately.
func (jm *JobManager) Refresh(ctx context.Context) (*Job, error) {
	tpl, err := jm.node.GetBlockTemplate(ctx, "")
	if err != nil {
		return nil, err
	}
	return jm.applyTemplate(tpl)
}

// Run maintains up-to-date templates using ZMQ triggers, HTTP long-polling, and periodic fallback ticks.
func (jm *JobManager) Run(ctx context.Context) {
	var wg sync.WaitGroup

	// Background HTTP long-poll loop
	wg.Add(1)
	go func() {
		defer wg.Done()
		jm.longPollLoop(ctx)
	}()

	ticker := time.NewTicker(jm.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-jm.zmqWakeCh:
			if _, err := jm.Refresh(ctx); err != nil && ctx.Err() == nil {
				jm.logger.Warn("template refresh on block signal failed", "err", err)
			}
		case <-ticker.C:
			if _, err := jm.Refresh(ctx); err != nil && ctx.Err() == nil {
				jm.logger.Warn("periodic template refresh failed", "err", err)
			}
		}
	}
}

func (jm *JobManager) longPollLoop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		jm.mu.RLock()
		lpID := jm.longPollID
		jm.mu.RUnlock()

		if lpID == "" {
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
				continue
			}
		}

		tpl, err := jm.node.GetBlockTemplate(ctx, lpID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			jm.logger.Debug("longpoll getblocktemplate ended", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 10*time.Second {
				backoff *= 2
			}
			continue
		}

		backoff = time.Second
		if _, err := jm.applyTemplate(tpl); err != nil && ctx.Err() == nil {
			jm.logger.Warn("apply longpoll template failed", "err", err)
		}
	}
}

func (jm *JobManager) applyTemplate(tpl *rpc.BlockTemplate) (*Job, error) {
	if tpl == nil {
		return nil, fmt.Errorf("nil block template")
	}

	prevInternal, err := bch.DisplayHexToInternal(tpl.PreviousBlockHash)
	if err != nil {
		return nil, fmt.Errorf("invalid template prevhash: %w", err)
	}
	stratumPrev, err := bch.FormatStratumPrevHash(tpl.PreviousBlockHash)
	if err != nil {
		return nil, fmt.Errorf("format stratum prevhash: %w", err)
	}

	bitsBytes, err := hex.DecodeString(tpl.Bits)
	if err != nil || len(bitsBytes) != 4 {
		return nil, fmt.Errorf("invalid template bits %q", tpl.Bits)
	}
	bits := binary.BigEndian.Uint32(bitsBytes)
	target := bch.CompactToBig(bits)
	if target.Sign() <= 0 {
		return nil, fmt.Errorf("invalid zero target for bits %s", tpl.Bits)
	}

	var auxFlags []byte
	if tpl.CoinbaseAux.Flags != "" {
		auxFlags, err = hex.DecodeString(tpl.CoinbaseAux.Flags)
		if err != nil {
			return nil, fmt.Errorf("invalid coinbaseaux flags: %w", err)
		}
	}

	coinb1, coinb2, err := bch.BuildCoinbaseParts(bch.CoinbaseParams{
		Height:           tpl.Height,
		ValueSatoshis:    tpl.CoinbaseValue,
		ScriptPubKey:     jm.payoutSPK,
		CoinbaseAuxFlags: auxFlags,
		Tag:              jm.coinbaseTag,
		ExtraNonce1Size:  jm.extraNonce1Size,
		ExtraNonce2Size:  jm.extraNonce2Size,
	})
	if err != nil {
		return nil, fmt.Errorf("build coinbase parts: %w", err)
	}

	rawTxs := make([][]byte, 0, len(tpl.Transactions))
	txHashes := make([][32]byte, 0, len(tpl.Transactions))
	for i, tx := range tpl.Transactions {
		raw, err := hex.DecodeString(tx.Data)
		if err != nil {
			return nil, fmt.Errorf("decode template tx[%d]: %w", i, err)
		}
		rawTxs = append(rawTxs, raw)
		txHashes = append(txHashes, bch.DoubleSHA256(raw))
	}

	branches := bch.BuildStratumMerkleBranches(txHashes)
	branchHex := make([]string, len(branches))
	for i, br := range branches {
		branchHex[i] = hex.EncodeToString(br[:])
	}

	diff1 := bch.CompactToBig(0x1d00ffff)
	netDiff := 1.0
	if target.Sign() > 0 {
		q, _ := new(big.Float).Quo(
			new(big.Float).SetPrec(128).SetInt(diff1),
			new(big.Float).SetPrec(128).SetInt(target),
		).Float64()
		if !math.IsNaN(q) && !math.IsInf(q, 0) {
			netDiff = q
		}
	}

	var versionBuf, ntimeBuf [4]byte
	binary.BigEndian.PutUint32(versionBuf[:], tpl.Version)
	binary.BigEndian.PutUint32(ntimeBuf[:], tpl.CurTime)

	jm.mu.Lock()
	if jm.current != nil && tpl.Height < jm.current.Height && time.Since(jm.current.CreatedAt) < 10*time.Second {
		cur := jm.current
		jm.mu.Unlock()
		jm.logger.Debug("ignoring out-of-order stale block template",
			"template_height", tpl.Height,
			"current_height", cur.Height,
		)
		return cur, nil
	}

	jobID := fmt.Sprintf("%08x", jm.seq.Add(1))
	cleanJobs := jm.lastPrev != "" && jm.lastPrev != tpl.PreviousBlockHash
	if jm.lastPrev == "" {
		cleanJobs = true
	}
	if cleanJobs {
		for _, oldJob := range jm.jobsByID {
			oldJob.markStale()
		}
	}

	job := &Job{
		ID:                jobID,
		Height:            tpl.Height,
		CoinbaseValue:     tpl.CoinbaseValue,
		Version:           tpl.Version,
		VersionHex:        hex.EncodeToString(versionBuf[:]),
		PrevHashDisplay:   tpl.PreviousBlockHash,
		PrevBlockInternal: prevInternal,
		StratumPrevHash:   stratumPrev,
		Bits:              bits,
		NBitsHex:          tpl.Bits,
		Target:            target,
		NetworkDiff:       netDiff,
		MinTime:           tpl.MinTime,
		CurTime:           tpl.CurTime,
		NTimeHex:          hex.EncodeToString(ntimeBuf[:]),
		Coinb1:            coinb1,
		Coinb2:            coinb2,
		Coinb1Hex:         hex.EncodeToString(coinb1),
		Coinb2Hex:         hex.EncodeToString(coinb2),
		MerkleBranches:    branches,
		MerkleBranchHex:   branchHex,
		RawTxs:            rawTxs,
		CleanJobs:         cleanJobs,
		CreatedAt:         time.Now(),
		seenShares:        make(map[string]struct{}),
	}

	jm.current = job
	jm.lastPrev = tpl.PreviousBlockHash
	jm.longPollID = tpl.LongPollID
	jm.jobsByID[job.ID] = job
	jm.jobOrder = append(jm.jobOrder, job.ID)
	for len(jm.jobOrder) > jm.maxRetained {
		evictID := jm.jobOrder[0]
		jm.jobOrder = jm.jobOrder[1:]
		delete(jm.jobsByID, evictID)
	}
	subs := append([]func(*Job){}, jm.subscribers...)
	jm.mu.Unlock()

	if cleanJobs {
		jm.sink.OnNewTemplate(job.Height, job.PrevHashDisplay, job.NetworkDiff)
	}
	for _, fn := range subs {
		fn(job)
	}
	return job, nil
}
