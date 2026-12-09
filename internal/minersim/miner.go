package minersim

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

// Config configures a Stratum v1 CPU miner simulator.
type Config struct {
	PoolAddr             string
	Worker               string
	Threads              int
	EnableVersionRolling bool
	MaxShares            int64
	MaxBlocks            int64
	Logger               *slog.Logger
}

// Snapshot holds thread-safe counters from a Miner run.
type Snapshot struct {
	Accepted int64
	Rejected int64
	Blocks   int64
	Hashes   uint64
}

type activeJob struct {
	jobID          string
	prevInternal   [32]byte
	coinb1         []byte
	coinb2         []byte
	merkleBranches [][32]byte
	baseVersion    uint32
	bits           uint32
	networkTarget  *big.Int
	ntime          uint32
	ntimeHex       string
}

type minerMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// Miner is a real Stratum v1 TCP client that hashes candidate block headers on CPU.
type Miner struct {
	cfg    Config
	logger *slog.Logger

	accepted atomic.Int64
	rejected atomic.Int64
	blocks   atomic.Int64
	hashes   atomic.Uint64

	writeMu sync.Mutex
	conn    net.Conn
	nextID  atomic.Uint64

	pendingMu     sync.Mutex
	pendingBlocks map[uint64]struct{}

	vrEnabled bool
	vrMask    uint32
	en1       []byte
	en2Size   int

	diffMu      sync.RWMutex
	shareDiff   float64
	shareTarget *big.Int
}

// New creates a Miner instance.
func New(cfg Config) *Miner {
	if cfg.PoolAddr == "" {
		cfg.PoolAddr = "127.0.0.1:3333"
	}
	if cfg.Worker == "" {
		cfg.Worker = "sim-worker"
	}
	if cfg.Threads <= 0 {
		cfg.Threads = 1
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Miner{
		cfg:           cfg,
		logger:        cfg.Logger,
		pendingBlocks: make(map[uint64]struct{}),
		shareDiff:     1.0,
		shareTarget:   bch.DifficultyToTarget(1.0),
	}
}

// Stats returns the current counters.
func (m *Miner) Stats() Snapshot {
	return Snapshot{
		Accepted: m.accepted.Load(),
		Rejected: m.rejected.Load(),
		Blocks:   m.blocks.Load(),
		Hashes:   m.hashes.Load(),
	}
}

// Run connects to the pool and mines until ctx is cancelled or MaxShares/MaxBlocks is reached.
func (m *Miner) Run(ctx context.Context) error {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", m.cfg.PoolAddr)
	if err != nil {
		return fmt.Errorf("dial pool %s: %w", m.cfg.PoolAddr, err)
	}
	m.conn = conn
	defer conn.Close()

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	go func() {
		<-runCtx.Done()
		_ = conn.Close()
	}()

	reader := bufio.NewReader(conn)
	if err := m.handshake(reader); err != nil {
		return err
	}

	var stopWorkers func()
	defer func() {
		if stopWorkers != nil {
			stopWorkers()
		}
	}()

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read from pool: %w", err)
		}
		var msg minerMsg
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		if msg.Method == "" {
			// Response to a mining.submit call.
			var respID uint64
			_ = json.Unmarshal(msg.ID, &respID)

			m.pendingMu.Lock()
			_, wasBlock := m.pendingBlocks[respID]
			delete(m.pendingBlocks, respID)
			m.pendingMu.Unlock()

			if len(msg.Error) > 0 && string(msg.Error) != "null" {
				m.rejected.Add(1)
				m.logger.Warn("share rejected", "err", string(msg.Error))
			} else if string(msg.Result) == "true" {
				acc := m.accepted.Add(1)
				if wasBlock {
					blkCount := m.blocks.Add(1)
					if m.cfg.MaxBlocks > 0 && blkCount >= m.cfg.MaxBlocks {
						cancelRun()
						return nil
					}
				}
				if m.cfg.MaxShares > 0 && acc >= m.cfg.MaxShares {
					cancelRun()
					return nil
				}
			}
			continue
		}

		switch msg.Method {
		case "mining.set_difficulty":
			var params []float64
			if err := json.Unmarshal(msg.Params, &params); err == nil && len(params) >= 1 && params[0] > 0 {
				m.diffMu.Lock()
				m.shareDiff = params[0]
				m.shareTarget = bch.DifficultyToTarget(params[0])
				m.diffMu.Unlock()
			}
		case "mining.notify":
			job, clean, err := m.parseNotify(msg.Params)
			if err != nil {
				m.logger.Warn("ignore invalid notify", "err", err)
				continue
			}
			if !clean && stopWorkers != nil {
				// Keep hashing current tip job unless clean_jobs forces immediate switch.
				continue
			}
			if stopWorkers != nil {
				stopWorkers()
			}
			stopWorkers = m.startJobWorkers(runCtx, cancelRun, job)
		}
	}
}

func (m *Miner) startJobWorkers(parentCtx context.Context, cancelRun context.CancelFunc, job *activeJob) func() {
	jCtx, cancel := context.WithCancel(parentCtx)
	var wg sync.WaitGroup
	for tid := 0; tid < m.cfg.Threads; tid++ {
		wg.Add(1)
		go func(threadID int) {
			defer wg.Done()
			m.mineLoop(jCtx, cancelRun, threadID, job)
		}(tid)
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

func (m *Miner) handshake(reader *bufio.Reader) error {
	if m.cfg.EnableVersionRolling {
		id := m.nextID.Add(1)
		if err := m.sendJSON(map[string]any{
			"id":     id,
			"method": "mining.configure",
			"params": []any{
				[]string{"version-rolling"},
				map[string]any{
					"version-rolling.mask":          "1fffe000",
					"version-rolling.min-bit-count": 2,
				},
			},
		}); err != nil {
			return err
		}
		resp, err := m.readUntilID(reader, id)
		if err != nil {
			return err
		}
		var res map[string]any
		if err := json.Unmarshal(resp.Result, &res); err == nil {
			if ok, _ := res["version-rolling"].(bool); ok {
				if maskStr, _ := res["version-rolling.mask"].(string); maskStr != "" {
					if v, err := strconv.ParseUint(maskStr, 16, 32); err == nil {
						m.vrEnabled = true
						m.vrMask = uint32(v)
					}
				}
			}
		}
	}

	subID := m.nextID.Add(1)
	if err := m.sendJSON(map[string]any{
		"id":     subID,
		"method": "mining.subscribe",
		"params": []any{"bch-miner-sim/1.0"},
	}); err != nil {
		return err
	}
	subResp, err := m.readUntilID(reader, subID)
	if err != nil {
		return err
	}
	var subTuple []json.RawMessage
	if err := json.Unmarshal(subResp.Result, &subTuple); err != nil || len(subTuple) < 3 {
		return errors.New("invalid mining.subscribe response")
	}
	var en1Hex string
	if err := json.Unmarshal(subTuple[1], &en1Hex); err != nil {
		return err
	}
	m.en1, err = hex.DecodeString(en1Hex)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(subTuple[2], &m.en2Size); err != nil || m.en2Size <= 0 {
		return errors.New("invalid extraNonce2 size")
	}

	authID := m.nextID.Add(1)
	if err := m.sendJSON(map[string]any{
		"id":     authID,
		"method": "mining.authorize",
		"params": []any{m.cfg.Worker, "x"},
	}); err != nil {
		return err
	}
	authResp, err := m.readUntilID(reader, authID)
	if err != nil {
		return err
	}
	var authOK bool
	if err := json.Unmarshal(authResp.Result, &authOK); err != nil || !authOK {
		return fmt.Errorf("worker authorization failed: %s", string(authResp.Error))
	}
	return nil
}

func (m *Miner) parseNotify(raw json.RawMessage) (*activeJob, bool, error) {
	var params []json.RawMessage
	if err := json.Unmarshal(raw, &params); err != nil || len(params) < 9 {
		return nil, false, errors.New("invalid notify params")
	}

	var jobID, prevHex, cb1Hex, cb2Hex, verHex, nbitsHex, ntimeHex string
	var branchHexes []string
	var clean bool

	if err := json.Unmarshal(params[0], &jobID); err != nil {
		return nil, false, err
	}
	_ = json.Unmarshal(params[1], &prevHex)
	_ = json.Unmarshal(params[2], &cb1Hex)
	_ = json.Unmarshal(params[3], &cb2Hex)
	_ = json.Unmarshal(params[4], &branchHexes)
	_ = json.Unmarshal(params[5], &verHex)
	_ = json.Unmarshal(params[6], &nbitsHex)
	_ = json.Unmarshal(params[7], &ntimeHex)
	_ = json.Unmarshal(params[8], &clean)

	prevInternal, err := bch.ParseStratumPrevHash(prevHex)
	if err != nil {
		return nil, false, err
	}
	cb1, err := hex.DecodeString(cb1Hex)
	if err != nil {
		return nil, false, err
	}
	cb2, err := hex.DecodeString(cb2Hex)
	if err != nil {
		return nil, false, err
	}
	branches := make([][32]byte, len(branchHexes))
	for i, bh := range branchHexes {
		b, err := hex.DecodeString(bh)
		if err != nil || len(b) != 32 {
			return nil, false, errors.New("invalid merkle branch")
		}
		copy(branches[i][:], b)
	}
	verBytes, err := hex.DecodeString(verHex)
	if err != nil || len(verBytes) != 4 {
		return nil, false, errors.New("invalid version hex")
	}
	bitsBytes, err := hex.DecodeString(nbitsHex)
	if err != nil || len(bitsBytes) != 4 {
		return nil, false, errors.New("invalid nbits hex")
	}
	ntimeBytes, err := hex.DecodeString(ntimeHex)
	if err != nil || len(ntimeBytes) != 4 {
		return nil, false, errors.New("invalid ntime hex")
	}

	bits := binary.BigEndian.Uint32(bitsBytes)
	return &activeJob{
		jobID:          jobID,
		prevInternal:   prevInternal,
		coinb1:         cb1,
		coinb2:         cb2,
		merkleBranches: branches,
		baseVersion:    binary.BigEndian.Uint32(verBytes),
		bits:           bits,
		networkTarget:  bch.CompactToBig(bits),
		ntime:          binary.BigEndian.Uint32(ntimeBytes),
		ntimeHex:       ntimeHex,
	}, clean, nil
}

func (m *Miner) mineLoop(ctx context.Context, cancelRun context.CancelFunc, threadID int, job *activeJob) {
	en2 := make([]byte, m.en2Size)
	en2[0] = byte(threadID)

	var en2Counter uint64
	var vrCounter uint32

	for {
		if ctx.Err() != nil {
			return
		}
		en2Counter++
		if m.en2Size >= 4 {
			// Embed threadID in the high byte so multi-threaded mining never collides on en2Size == 4.
			val := (uint32(threadID&0xff) << 24) | (uint32(en2Counter) & 0x00ffffff)
			binary.BigEndian.PutUint32(en2[m.en2Size-4:], val)
		} else {
			en2[m.en2Size-1] = byte(en2Counter)
		}
		en2Hex := hex.EncodeToString(en2)

		cb := bch.AssembleCoinbase(job.coinb1, m.en1, en2, job.coinb2)
		cbHash := bch.DoubleSHA256(cb)
		merkleRoot := bch.ComputeMerkleRootFromBranches(cbHash, job.merkleBranches)

		var rolledBits uint32
		effVersion := job.baseVersion
		if m.vrEnabled && m.vrMask != 0 {
			vrCounter++
			// Deterministic non-zero BIP320 rolled bits strictly inside m.vrMask.
			rolledBits = ((vrCounter << 13) ^ (uint32(threadID) << 17)) & m.vrMask
			effVersion = (job.baseVersion &^ m.vrMask) | rolledBits
		}

		hdr := bch.BlockHeader{
			Version:    effVersion,
			PrevBlock:  job.prevInternal,
			MerkleRoot: merkleRoot,
			Timestamp:  job.ntime,
			Bits:       job.bits,
		}

		for nonce := uint32(0); nonce < 100_000; nonce++ {
			if nonce&0x3ff == 0 {
				if ctx.Err() != nil {
					return
				}
				m.hashes.Add(1024)
			}
			hdr.Nonce = nonce
			h := hdr.Hash()

			m.diffMu.RLock()
			target := m.shareTarget
			m.diffMu.RUnlock()

			isBlock := bch.MeetsTarget(h, job.networkTarget)
			if isBlock || bch.MeetsTarget(h, target) {
				nonceHex := fmt.Sprintf("%08x", nonce)
				params := []any{m.cfg.Worker, job.jobID, en2Hex, job.ntimeHex, nonceHex}
				if m.vrEnabled {
					params = append(params, fmt.Sprintf("%08x", rolledBits))
				}
				subID := m.nextID.Add(1)
				if isBlock {
					m.pendingMu.Lock()
					m.pendingBlocks[subID] = struct{}{}
					m.pendingMu.Unlock()
				}
				_ = m.sendJSON(map[string]any{
					"id":     subID,
					"method": "mining.submit",
					"params": params,
				})
				if isBlock {
					m.logger.Info("miner-sim submitted candidate block", "hash", bch.HashToDisplayHex(h))
					// Pause briefly for clean_jobs notification from pool.
					select {
					case <-ctx.Done():
						return
					case <-time.After(500 * time.Millisecond):
					}
				}
			}
		}
	}
}

func (m *Miner) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	_ = m.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = m.conn.Write(b)
	return err
}

func (m *Miner) readUntilID(reader *bufio.Reader, targetID uint64) (*minerMsg, error) {
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var msg minerMsg
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.Method == "mining.set_difficulty" {
			var params []float64
			if json.Unmarshal(msg.Params, &params) == nil && len(params) >= 1 && params[0] > 0 {
				m.diffMu.Lock()
				m.shareDiff = params[0]
				m.shareTarget = bch.DifficultyToTarget(params[0])
				m.diffMu.Unlock()
			}
			continue
		}
		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			continue
		}
		var id uint64
		if err := json.Unmarshal(msg.ID, &id); err == nil && id == targetID {
			return &msg, nil
		}
	}
}
