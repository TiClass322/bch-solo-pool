package bch

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// MinCoinbaseScriptSigLen and MaxCoinbaseScriptSigLen are Bitcoin/BCH consensus bounds.
	MinCoinbaseScriptSigLen = 2
	MaxCoinbaseScriptSigLen = 100

	// MinBCHTxSize is the BCH consensus minimum transaction size since May 2023.
	MinBCHTxSize = 65
)

// EncodeVarInt encodes an unsigned integer using Bitcoin CompactSize format.
func EncodeVarInt(n uint64) []byte {
	switch {
	case n < 0xfd:
		return []byte{byte(n)}
	case n <= 0xffff:
		b := make([]byte, 3)
		b[0] = 0xfd
		binary.LittleEndian.PutUint16(b[1:], uint16(n))
		return b
	case n <= 0xffffffff:
		b := make([]byte, 5)
		b[0] = 0xfe
		binary.LittleEndian.PutUint32(b[1:], uint32(n))
		return b
	default:
		b := make([]byte, 9)
		b[0] = 0xff
		binary.LittleEndian.PutUint64(b[1:], n)
		return b
	}
}

// EncodeBIP34Height encodes a block height using minimal CScript serialization per BIP34.
// Heights 1..16 MUST use OP_1..OP_16 (0x51..0x60) rather than a 1-byte data push.
func EncodeBIP34Height(height int64) ([]byte, error) {
	if height < 0 {
		return nil, fmt.Errorf("block height must be non-negative, got %d", height)
	}
	if height == 0 {
		return []byte{0x00}, nil
	}
	if height <= 16 {
		return []byte{byte(0x50 + height)}, nil
	}

	var buf [9]byte
	n := 0
	v := uint64(height)
	for v > 0 {
		buf[n] = byte(v & 0xff)
		v >>= 8
		n++
	}
	// CScriptNum is signed; if MSB is set, append a 0x00 sign byte to keep height positive.
	if buf[n-1]&0x80 != 0 {
		buf[n] = 0x00
		n++
	}

	out := make([]byte, 1+n)
	out[0] = byte(n)
	copy(out[1:], buf[:n])
	return out, nil
}

// CoinbaseParams holds all inputs required to construct a non-SegWit BCH coinbase split.
type CoinbaseParams struct {
	Height           int64
	ValueSatoshis    int64
	ScriptPubKey     []byte
	CoinbaseAuxFlags []byte
	Tag              []byte
	ExtraNonce1Size  int
	ExtraNonce2Size  int
}

// BuildCoinbaseParts builds Stratum v1 coinb1 and coinb2 for a Bitcoin Cash block.
// CoinbaseTx = coinb1 || extraNonce1 || extraNonce2 || coinb2.
func BuildCoinbaseParts(p CoinbaseParams) (coinb1, coinb2 []byte, err error) {
	if p.ValueSatoshis < 0 {
		return nil, nil, fmt.Errorf("coinbase value must be non-negative, got %d", p.ValueSatoshis)
	}
	if len(p.ScriptPubKey) == 0 {
		return nil, nil, errors.New("payout scriptPubKey must not be empty")
	}
	if p.ExtraNonce1Size <= 0 || p.ExtraNonce2Size <= 0 {
		return nil, nil, errors.New("extraNonce1 and extraNonce2 sizes must be positive")
	}

	heightBytes, err := EncodeBIP34Height(p.Height)
	if err != nil {
		return nil, nil, err
	}

	scriptPrefix := make([]byte, 0, len(heightBytes)+len(p.CoinbaseAuxFlags)+len(p.Tag)+4)
	scriptPrefix = append(scriptPrefix, heightBytes...)
	if len(p.CoinbaseAuxFlags) > 0 {
		scriptPrefix = append(scriptPrefix, p.CoinbaseAuxFlags...)
	}
	if len(p.Tag) > 0 {
		pushed, err := pushScriptData(p.Tag)
		if err != nil {
			return nil, nil, fmt.Errorf("coinbase tag: %w", err)
		}
		scriptPrefix = append(scriptPrefix, pushed...)
	}

	baseScriptLen := len(scriptPrefix) + p.ExtraNonce1Size + p.ExtraNonce2Size
	if baseScriptLen > MaxCoinbaseScriptSigLen {
		return nil, nil, fmt.Errorf("coinbase scriptSig length %d exceeds consensus max %d", baseScriptLen, MaxCoinbaseScriptSigLen)
	}

	spkLenVarInt := EncodeVarInt(uint64(len(p.ScriptPubKey)))
	// Fixed transaction size without scriptSig suffix and assuming scriptSigLen < 0xfd (1 byte).
	baseTxLen := 4 + 1 + 32 + 4 + 1 + baseScriptLen + 4 + 1 + 8 + len(spkLenVarInt) + len(p.ScriptPubKey) + 4

	padLen := 0
	if baseTxLen < MinBCHTxSize {
		padLen = MinBCHTxSize - baseTxLen
	}
	// Ensure scriptSig also satisfies the 2-byte minimum.
	if baseScriptLen+padLen < MinCoinbaseScriptSigLen {
		if need := MinCoinbaseScriptSigLen - (baseScriptLen + padLen); need > 0 {
			padLen += need
		}
	}

	totalScriptLen := baseScriptLen + padLen
	if totalScriptLen < MinCoinbaseScriptSigLen || totalScriptLen > MaxCoinbaseScriptSigLen {
		return nil, nil, fmt.Errorf("final coinbase scriptSig length %d out of consensus bounds [%d..%d]",
			totalScriptLen, MinCoinbaseScriptSigLen, MaxCoinbaseScriptSigLen)
	}

	scriptLenVarInt := EncodeVarInt(uint64(totalScriptLen))
	coinb1 = make([]byte, 0, 4+1+32+4+len(scriptLenVarInt)+len(scriptPrefix))
	coinb1 = binary.LittleEndian.AppendUint32(coinb1, 1) // tx version 1 (non-SegWit)
	coinb1 = append(coinb1, 0x01)                        // input count = 1
	coinb1 = append(coinb1, make([]byte, 32)...)         // null prevout hash
	coinb1 = append(coinb1, 0xff, 0xff, 0xff, 0xff)      // prevout index = 0xffffffff
	coinb1 = append(coinb1, scriptLenVarInt...)
	coinb1 = append(coinb1, scriptPrefix...)

	coinb2 = make([]byte, 0, padLen+4+1+8+len(spkLenVarInt)+len(p.ScriptPubKey)+4)
	if padLen > 0 {
		coinb2 = append(coinb2, make([]byte, padLen)...)
	}
	coinb2 = append(coinb2, 0xff, 0xff, 0xff, 0xff) // sequence
	coinb2 = append(coinb2, 0x01)                   // output count = 1 (no witness commitment)
	coinb2 = binary.LittleEndian.AppendUint64(coinb2, uint64(p.ValueSatoshis))
	coinb2 = append(coinb2, spkLenVarInt...)
	coinb2 = append(coinb2, p.ScriptPubKey...)
	coinb2 = append(coinb2, 0x00, 0x00, 0x00, 0x00) // locktime = 0

	return coinb1, coinb2, nil
}

// AssembleCoinbase joins coinb1, extraNonce1, extraNonce2, and coinb2 into a raw transaction.
func AssembleCoinbase(coinb1, extraNonce1, extraNonce2, coinb2 []byte) []byte {
	tx := make([]byte, 0, len(coinb1)+len(extraNonce1)+len(extraNonce2)+len(coinb2))
	tx = append(tx, coinb1...)
	tx = append(tx, extraNonce1...)
	tx = append(tx, extraNonce2...)
	tx = append(tx, coinb2...)
	return tx
}

func pushScriptData(data []byte) ([]byte, error) {
	if len(data) <= 75 {
		out := make([]byte, 1+len(data))
		out[0] = byte(len(data))
		copy(out[1:], data)
		return out, nil
	}
	if len(data) <= 255 {
		out := make([]byte, 2+len(data))
		out[0] = 0x4c // OP_PUSHDATA1
		out[1] = byte(len(data))
		copy(out[2:], data)
		return out, nil
	}
	return nil, fmt.Errorf("push data too large (%d bytes)", len(data))
}
