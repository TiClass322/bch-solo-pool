package rpc

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

// MockNodeConfig configures the built-in cryptographic BCH regtest mock node.
type MockNodeConfig struct {
	StartHeight   int64
	Bits          uint32
	CoinbaseValue int64
	Chain         string
}

// AcceptedBlock records a block cryptographically validated and accepted by MockNode.
type AcceptedBlock struct {
	Height int64
	Hash   string
	Header bch.BlockHeader
	RawHex string
}

// MockNode implements NodeClient and an HTTP JSON-RPC handler for local testing and --demo mode.
// Unlike a stub, SubmitBlock verifies prevhash, nBits, PoW target, non-SegWit tx framing, and Merkle root.
type MockNode struct {
	mu              sync.Mutex
	height          int64
	bits            uint32
	coinbaseValue   int64
	chain           string
	tipHash         [32]byte
	longPollSeq     uint64
	accepted        []AcceptedBlock
	longPollWaiters []chan struct{}
	rejectNext      string
}

// NewMockNode creates a MockNode with sensible regtest defaults.
func NewMockNode(cfg MockNodeConfig) *MockNode {
	if cfg.StartHeight <= 0 {
		cfg.StartHeight = 501
	}
	if cfg.Bits == 0 {
		cfg.Bits = 0x207fffff // standard Bitcoin/BCH regtest trivial PoW target
	}
	if cfg.CoinbaseValue <= 0 {
		cfg.CoinbaseValue = 312500000 // 3.125 BCH
	}
	if cfg.Chain == "" {
		cfg.Chain = "regtest"
	}

	var seed [32]byte
	binary.LittleEndian.PutUint64(seed[:8], uint64(cfg.StartHeight-1))
	tip := bch.DoubleSHA256(seed[:])

	return &MockNode{
		height:        cfg.StartHeight,
		bits:          cfg.Bits,
		coinbaseValue: cfg.CoinbaseValue,
		chain:         cfg.Chain,
		tipHash:       tip,
		longPollSeq:   1,
	}
}

// SetRejectNext forces the next SubmitBlock call to return a simulated consensus rejection string.
func (m *MockNode) SetRejectNext(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rejectNext = reason
}

// AcceptedBlocks returns a copy of all accepted blocks.
func (m *MockNode) AcceptedBlocks() []AcceptedBlock {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]AcceptedBlock, len(m.accepted))
	copy(out, m.accepted)
	return out
}

// InjectNewTip advances the mock chain tip (simulating another miner finding a block) and wakes longpoll callers.
func (m *MockNode) InjectNewTip() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var buf [40]byte
	copy(buf[:32], m.tipHash[:])
	binary.LittleEndian.PutUint64(buf[32:], uint64(m.height))
	m.tipHash = bch.DoubleSHA256(buf[:])
	m.height++
	m.longPollSeq++
	m.wakeWaitersLocked()
	return bch.HashToDisplayHex(m.tipHash)
}

func (m *MockNode) wakeWaitersLocked() {
	for _, ch := range m.longPollWaiters {
		close(ch)
	}
	m.longPollWaiters = nil
}

// GetBlockTemplate returns the current template, or blocks if longPollID matches the current tip.
func (m *MockNode) GetBlockTemplate(ctx context.Context, longPollID string) (*BlockTemplate, error) {
	for {
		m.mu.Lock()
		curLP := fmt.Sprintf("lp-%d", m.longPollSeq)
		if longPollID == "" || longPollID != curLP {
			tpl := m.buildTemplateLocked(curLP)
			m.mu.Unlock()
			return tpl, nil
		}
		waitCh := make(chan struct{})
		m.longPollWaiters = append(m.longPollWaiters, waitCh)
		m.mu.Unlock()

		select {
		case <-waitCh:
			// Tip changed; loop and emit fresh template.
		case <-ctx.Done():
			m.mu.Lock()
			for i, ch := range m.longPollWaiters {
				if ch == waitCh {
					m.longPollWaiters = append(m.longPollWaiters[:i], m.longPollWaiters[i+1:]...)
					break
				}
			}
			m.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (m *MockNode) buildTemplateLocked(lpID string) *BlockTemplate {
	now := uint32(time.Now().Unix())
	target := bch.CompactToBig(m.bits)
	targetBytes := target.FillBytes(make([]byte, 32))
	var bitsBytes [4]byte
	binary.BigEndian.PutUint32(bitsBytes[:], m.bits)

	return &BlockTemplate{
		Version:           0x20000000,
		PreviousBlockHash: bch.HashToDisplayHex(m.tipHash),
		Transactions:      nil,
		CoinbaseAux:       CoinbaseAux{Flags: ""},
		CoinbaseValue:     m.coinbaseValue,
		LongPollID:        lpID,
		Target:            hex.EncodeToString(targetBytes),
		MinTime:           now - 600,
		CurTime:           now,
		Bits:              hex.EncodeToString(bitsBytes[:]),
		Height:            m.height,
	}
}

// SubmitBlock cryptographically verifies the full serialized block and updates chain tip on success.
func (m *MockNode) SubmitBlock(_ context.Context, blockHex string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.rejectNext != "" {
		reason := m.rejectNext
		m.rejectNext = ""
		return fmt.Errorf("submitblock rejected: %s", reason)
	}

	raw, err := hex.DecodeString(blockHex)
	if err != nil {
		return fmt.Errorf("submitblock rejected: invalid-hex")
	}
	if len(raw) < 80+1+bch.MinBCHTxSize {
		return fmt.Errorf("submitblock rejected: bad-blk-length")
	}

	hdr := bch.BlockHeader{
		Version:   binary.LittleEndian.Uint32(raw[0:4]),
		Timestamp: binary.LittleEndian.Uint32(raw[68:72]),
		Bits:      binary.LittleEndian.Uint32(raw[72:76]),
		Nonce:     binary.LittleEndian.Uint32(raw[76:80]),
	}
	copy(hdr.PrevBlock[:], raw[4:36])
	copy(hdr.MerkleRoot[:], raw[36:68])

	if hdr.PrevBlock != m.tipHash {
		return fmt.Errorf("submitblock rejected: prev-blk-not-found")
	}
	if hdr.Bits != m.bits {
		return fmt.Errorf("submitblock rejected: bad-diffbits")
	}

	target := bch.CompactToBig(m.bits)
	blkHash := hdr.Hash()
	if !bch.MeetsTarget(blkHash, target) {
		return fmt.Errorf("submitblock rejected: high-hash")
	}

	txCount, off, err := readVarInt(raw, 80)
	if err != nil || txCount == 0 {
		return fmt.Errorf("submitblock rejected: bad-txns-empty")
	}

	txHashes := make([][32]byte, 0, txCount)
	for i := uint64(0); i < txCount; i++ {
		txLen, err := measureLegacyTx(raw[off:])
		if err != nil {
			return fmt.Errorf("submitblock rejected: bad-tx-parse (%v)", err)
		}
		if txLen < bch.MinBCHTxSize {
			return fmt.Errorf("submitblock rejected: bad-txns-undersize")
		}
		txBytes := raw[off : off+txLen]
		txHashes = append(txHashes, bch.DoubleSHA256(txBytes))
		off += txLen
	}
	if off != len(raw) {
		return fmt.Errorf("submitblock rejected: trailing-bytes")
	}

	computedMerkle := bch.ComputeFullMerkleRoot(txHashes)
	if computedMerkle != hdr.MerkleRoot {
		return fmt.Errorf("submitblock rejected: bad-txnmrklroot")
	}

	displayHash := bch.HashToDisplayHex(blkHash)
	m.accepted = append(m.accepted, AcceptedBlock{
		Height: m.height,
		Hash:   displayHash,
		Header: hdr,
		RawHex: blockHex,
	})
	m.tipHash = blkHash
	m.height++
	m.longPollSeq++
	m.wakeWaitersLocked()
	return nil
}

// GetBlockchainInfo returns simulated chain status.
func (m *MockNode) GetBlockchainInfo(_ context.Context) (*BlockchainInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	diff1 := bch.CompactToBig(0x1d00ffff)
	curTarget := bch.CompactToBig(m.bits)
	diff := 1.0
	if curTarget.Sign() > 0 {
		q, _ := new(big.Float).Quo(
			new(big.Float).SetPrec(128).SetInt(diff1),
			new(big.Float).SetPrec(128).SetInt(curTarget),
		).Float64()
		diff = q
	}

	return &BlockchainInfo{
		Chain:                m.chain,
		Blocks:               m.height - 1,
		Headers:              m.height - 1,
		BestBlockHash:        bch.HashToDisplayHex(m.tipHash),
		Difficulty:           diff,
		Pruned:               true,
		VerificationProgress: 1.0,
	}, nil
}

// HTTPHandler exposes MockNode over JSON-RPC HTTP so BCHNClient can talk to it in tests.
func (m *MockNode) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		var result any
		switch req.Method {
		case "getblockchaininfo":
			info, err := m.GetBlockchainInfo(r.Context())
			if err != nil {
				writeRPCError(w, req.ID, -1, err.Error())
				return
			}
			result = info
		case "getblocktemplate":
			lp := ""
			if len(req.Params) > 0 {
				if obj, ok := req.Params[0].(map[string]any); ok {
					if v, ok := obj["longpollid"].(string); ok {
						lp = v
					}
				}
			}
			tpl, err := m.GetBlockTemplate(r.Context(), lp)
			if err != nil {
				writeRPCError(w, req.ID, -1, err.Error())
				return
			}
			result = tpl
		case "submitblock":
			if len(req.Params) < 1 {
				writeRPCError(w, req.ID, -8, "missing block hex")
				return
			}
			blockHex, _ := req.Params[0].(string)
			err := m.SubmitBlock(r.Context(), blockHex)
			if err != nil {
				// Return the rejection reason string in result, matching BCHN submitblock behavior.
				const pfx = "submitblock rejected: "
				msg := err.Error()
				if len(msg) > len(pfx) && msg[:len(pfx)] == pfx {
					msg = msg[len(pfx):]
				}
				result = msg
			} else {
				result = nil
			}
		default:
			writeRPCError(w, req.ID, -32601, "method not found")
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": result,
			"error":  nil,
			"id":     json.RawMessage(fmt.Sprintf("%d", req.ID)),
		})
	})
}

func writeRPCError(w http.ResponseWriter, id uint64, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"result": nil,
		"error":  rpcError{Code: code, Message: msg},
		"id":     id,
	})
}

func readVarInt(b []byte, off int) (uint64, int, error) {
	if off >= len(b) {
		return 0, off, errors.New("unexpected EOF reading varint")
	}
	tag := b[off]
	switch {
	case tag < 0xfd:
		return uint64(tag), off + 1, nil
	case tag == 0xfd:
		if off+3 > len(b) {
			return 0, off, errors.New("unexpected EOF reading varint16")
		}
		return uint64(binary.LittleEndian.Uint16(b[off+1 : off+3])), off + 3, nil
	case tag == 0xfe:
		if off+5 > len(b) {
			return 0, off, errors.New("unexpected EOF reading varint32")
		}
		return uint64(binary.LittleEndian.Uint32(b[off+1 : off+5])), off + 5, nil
	default:
		if off+9 > len(b) {
			return 0, off, errors.New("unexpected EOF reading varint64")
		}
		return binary.LittleEndian.Uint64(b[off+1 : off+9]), off + 9, nil
	}
}

func measureLegacyTx(b []byte) (int, error) {
	if len(b) < 10 {
		return 0, errors.New("tx too short")
	}
	off := 4 // version
	vinCount, off, err := readVarInt(b, off)
	if err != nil {
		return 0, err
	}
	for i := uint64(0); i < vinCount; i++ {
		if off+36 > len(b) {
			return 0, errors.New("input outpoint truncated")
		}
		off += 36
		scriptLen, nextOff, err := readVarInt(b, off)
		if err != nil {
			return 0, err
		}
		off = nextOff
		if off+4 > len(b) || scriptLen > uint64(len(b)-off-4) {
			return 0, errors.New("input script truncated")
		}
		off += int(scriptLen) + 4
	}

	voutCount, off, err := readVarInt(b, off)
	if err != nil {
		return 0, err
	}
	for i := uint64(0); i < voutCount; i++ {
		if off+8 > len(b) {
			return 0, errors.New("output value truncated")
		}
		off += 8
		spkLen, nextOff, err := readVarInt(b, off)
		if err != nil {
			return 0, err
		}
		off = nextOff
		if spkLen > uint64(len(b)-off) {
			return 0, errors.New("output script truncated")
		}
		off += int(spkLen)
	}
	if off+4 > len(b) {
		return 0, errors.New("locktime truncated")
	}
	return off + 4, nil
}
