package bch

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
)

// diff1Target is Bitcoin's difficulty-1 target (0x1d00ffff).
var diff1Target = CompactToBig(0x1d00ffff)

var maxTarget256 = func() *big.Int {
	one := big.NewInt(1)
	max := new(big.Int).Lsh(one, 256)
	return max.Sub(max, one)
}()

// BlockHeader represents an 80-byte Bitcoin Cash block header.
// PrevBlock and MerkleRoot are stored in internal byte order (little-endian hash bytes).
type BlockHeader struct {
	Version    uint32
	PrevBlock  [32]byte
	MerkleRoot [32]byte
	Timestamp  uint32
	Bits       uint32
	Nonce      uint32
}

// Serialize encodes the block header into its consensus 80-byte representation.
func (h BlockHeader) Serialize() [80]byte {
	var out [80]byte
	binary.LittleEndian.PutUint32(out[0:4], h.Version)
	copy(out[4:36], h.PrevBlock[:])
	copy(out[36:68], h.MerkleRoot[:])
	binary.LittleEndian.PutUint32(out[68:72], h.Timestamp)
	binary.LittleEndian.PutUint32(out[72:76], h.Bits)
	binary.LittleEndian.PutUint32(out[76:80], h.Nonce)
	return out
}

// Hash computes the block header hash (Double-SHA256) in internal byte order.
func (h BlockHeader) Hash() [32]byte {
	raw := h.Serialize()
	return DoubleSHA256(raw[:])
}

// ReverseBytes returns a new byte slice with reversed byte order.
func ReverseBytes(b []byte) []byte {
	out := make([]byte, len(b))
	for i := range b {
		out[i] = b[len(b)-1-i]
	}
	return out
}

// HashToDisplayHex formats an internal 32-byte hash into standard big-endian RPC/explorer hex.
func HashToDisplayHex(h [32]byte) string {
	return hex.EncodeToString(ReverseBytes(h[:]))
}

// DisplayHexToInternal parses a 64-char big-endian display hash hex into internal byte order.
func DisplayHexToInternal(hexStr string) ([32]byte, error) {
	var out [32]byte
	b, err := hex.DecodeString(hexStr)
	if err != nil {
		return out, fmt.Errorf("invalid hex hash: %w", err)
	}
	if len(b) != 32 {
		return out, fmt.Errorf("expected 32-byte hash, got %d bytes", len(b))
	}
	copy(out[:], ReverseBytes(b))
	return out, nil
}

// FormatStratumPrevHash converts a 64-char big-endian display prevhash (from getblocktemplate)
// into Stratum v1 prevhash hex by reversing the order of its eight 4-byte words.
func FormatStratumPrevHash(prevHashDisplayHex string) (string, error) {
	b, err := hex.DecodeString(prevHashDisplayHex)
	if err != nil {
		return "", fmt.Errorf("invalid prevhash hex: %w", err)
	}
	if len(b) != 32 {
		return "", fmt.Errorf("prevhash must be 32 bytes, got %d", len(b))
	}
	out := make([]byte, 32)
	for i := 0; i < 8; i++ {
		src := (7 - i) * 4
		dst := i * 4
		copy(out[dst:dst+4], b[src:src+4])
	}
	return hex.EncodeToString(out), nil
}

// ParseStratumPrevHash converts a Stratum v1 prevhash hex string into internal 32-byte header order
// by byte-reversing each 4-byte word.
func ParseStratumPrevHash(stratumPrevHashHex string) ([32]byte, error) {
	var out [32]byte
	b, err := hex.DecodeString(stratumPrevHashHex)
	if err != nil {
		return out, fmt.Errorf("invalid stratum prevhash hex: %w", err)
	}
	if len(b) != 32 {
		return out, fmt.Errorf("stratum prevhash must be 32 bytes, got %d", len(b))
	}
	for i := 0; i < 32; i += 4 {
		out[i] = b[i+3]
		out[i+1] = b[i+2]
		out[i+2] = b[i+1]
		out[i+3] = b[i]
	}
	return out, nil
}

// CompactToBig converts Bitcoin's 32-bit compact nBits representation into a 256-bit target.
func CompactToBig(bits uint32) *big.Int {
	exponent := bits >> 24
	mantissa := bits & 0x007fffff
	if bits&0x00800000 != 0 {
		// Negative compact targets are invalid for PoW.
		return big.NewInt(0)
	}
	t := new(big.Int).SetUint64(uint64(mantissa))
	if exponent <= 3 {
		t.Rsh(t, uint(8*(3-exponent)))
	} else {
		t.Lsh(t, uint(8*(exponent-3)))
	}
	return t
}

// HashToBig converts a 32-byte internal PoW hash (little-endian unsigned integer) to *big.Int.
func HashToBig(hashInternal [32]byte) *big.Int {
	return new(big.Int).SetBytes(ReverseBytes(hashInternal[:]))
}

// MeetsTarget performs an exact integer comparison: HashToBig(hash) <= target.
func MeetsTarget(hashInternal [32]byte, target *big.Int) bool {
	if target == nil || target.Sign() <= 0 {
		return false
	}
	return HashToBig(hashInternal).Cmp(target) <= 0
}

// HashToDifficulty computes the share/block difficulty relative to Bitcoin difficulty-1 (0x1d00ffff).
func HashToDifficulty(hashInternal [32]byte) float64 {
	hb := HashToBig(hashInternal)
	if hb.Sign() == 0 {
		return math.MaxFloat64
	}
	num := new(big.Float).SetPrec(128).SetInt(diff1Target)
	den := new(big.Float).SetPrec(128).SetInt(hb)
	res, _ := new(big.Float).Quo(num, den).Float64()
	return res
}

// DifficultyToTarget converts a floating-point share difficulty into a 256-bit integer target.
func DifficultyToTarget(diff float64) *big.Int {
	if diff <= 0 || math.IsNaN(diff) || math.IsInf(diff, 0) {
		return big.NewInt(0)
	}
	num := new(big.Float).SetPrec(128).SetInt(diff1Target)
	den := new(big.Float).SetPrec(128).SetFloat64(diff)
	quo := new(big.Float).Quo(num, den)
	target, _ := quo.Int(nil)
	if target.Cmp(maxTarget256) > 0 {
		return new(big.Int).Set(maxTarget256)
	}
	return target
}

// SerializeFullBlock serializes an 80-byte header, transaction count, coinbase, and raw non-coinbase txs.
func SerializeFullBlock(header BlockHeader, coinbaseTx []byte, rawTxs [][]byte) []byte {
	rawHdr := header.Serialize()
	txCountVar := EncodeVarInt(uint64(1 + len(rawTxs)))

	totalSize := len(rawHdr) + len(txCountVar) + len(coinbaseTx)
	for _, tx := range rawTxs {
		totalSize += len(tx)
	}

	out := make([]byte, 0, totalSize)
	out = append(out, rawHdr[:]...)
	out = append(out, txCountVar...)
	out = append(out, coinbaseTx...)
	for _, tx := range rawTxs {
		out = append(out, tx...)
	}
	return out
}
