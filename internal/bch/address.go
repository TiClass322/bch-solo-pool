package bch

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// Network identifies a Bitcoin Cash network.
type Network string

const (
	NetworkMainnet  Network = "mainnet"
	NetworkTestnet4 Network = "testnet4"
	NetworkChipnet  Network = "chipnet"
	NetworkRegtest  Network = "regtest"
)

// ParseNetwork validates and normalizes a network name.
func ParseNetwork(s string) (Network, error) {
	switch Network(strings.ToLower(strings.TrimSpace(s))) {
	case NetworkMainnet:
		return NetworkMainnet, nil
	case NetworkTestnet4:
		return NetworkTestnet4, nil
	case NetworkChipnet:
		return NetworkChipnet, nil
	case NetworkRegtest:
		return NetworkRegtest, nil
	default:
		return "", fmt.Errorf("unsupported BCH network %q", s)
	}
}

// CashAddrPrefix returns the expected CashAddr human-readable prefix for the network.
func (n Network) CashAddrPrefix() (string, error) {
	switch n {
	case NetworkMainnet:
		return "bitcoincash", nil
	case NetworkTestnet4, NetworkChipnet:
		return "bchtest", nil
	case NetworkRegtest:
		return "bchreg", nil
	default:
		return "", fmt.Errorf("unsupported BCH network %q", n)
	}
}

// MatchesNodeChain reports whether BCHN's getblockchaininfo "chain" field matches net.
func MatchesNodeChain(net Network, nodeChain string) bool {
	chain := strings.ToLower(strings.TrimSpace(nodeChain))
	switch net {
	case NetworkMainnet:
		return chain == "main"
	case NetworkTestnet4:
		return chain == "test4"
	case NetworkChipnet:
		return chain == "chipnet"
	case NetworkRegtest:
		return chain == "regtest"
	default:
		return false
	}
}

const cashAddrAlphabet = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

var cashAddrRevAlphabet = func() [128]int8 {
	var t [128]int8
	for i := range t {
		t[i] = -1
	}
	for i, ch := range cashAddrAlphabet {
		t[ch] = int8(i)
	}
	return t
}()

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var base58RevAlphabet = func() [128]int8 {
	var t [128]int8
	for i := range t {
		t[i] = -1
	}
	for i, ch := range base58Alphabet {
		t[ch] = int8(i)
	}
	return t
}()

var cashAddrSizeByCode = [8]int{20, 24, 28, 32, 40, 48, 56, 64}

// DecodeAddressToScriptPubKey decodes a BCH CashAddr or Legacy Base58Check address
// into its consensus scriptPubKey bytes for the given network.
func DecodeAddressToScriptPubKey(addr string, net Network) ([]byte, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("address must not be empty")
	}
	expectedPrefix, err := net.CashAddrPrefix()
	if err != nil {
		return nil, err
	}

	// CashAddr always uses ':' when prefixed; prefixless CashAddr uses base32 chars.
	if strings.Contains(addr, ":") {
		return decodeCashAddr(addr, expectedPrefix)
	}
	// Try CashAddr without prefix if all characters are in the CashAddr alphabet (case-insensitive).
	if looksLikePrefixlessCashAddr(addr) {
		if err := checkNoMixedCase(addr); err != nil {
			return nil, err
		}
		return decodeCashAddr(expectedPrefix+":"+strings.ToLower(addr), expectedPrefix)
	}
	return decodeLegacyBase58Check(addr, net)
}

func looksLikePrefixlessCashAddr(s string) bool {
	if len(s) < 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c >= 128 || cashAddrRevAlphabet[c] < 0 {
			return false
		}
	}
	// Note: mixed case is still rejected inside decodeCashAddr; returning true routes it cleanly.
	return true
}

func decodeCashAddr(addr, expectedPrefix string) ([]byte, error) {
	if err := checkNoMixedCase(addr); err != nil {
		return nil, err
	}
	lower := strings.ToLower(addr)
	parts := strings.Split(lower, ":")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) < 8 {
		return nil, errors.New("invalid CashAddr format")
	}
	prefix, payloadStr := parts[0], parts[1]
	if prefix != expectedPrefix {
		return nil, fmt.Errorf("CashAddr network prefix %q does not match expected %q", prefix, expectedPrefix)
	}

	data5 := make([]byte, len(payloadStr))
	for i := 0; i < len(payloadStr); i++ {
		c := payloadStr[i]
		if c >= 128 || cashAddrRevAlphabet[c] < 0 {
			return nil, fmt.Errorf("invalid CashAddr character %q", c)
		}
		data5[i] = byte(cashAddrRevAlphabet[c])
	}

	if cashAddrPolymod(prefix, data5) != 0 {
		return nil, errors.New("invalid CashAddr checksum")
	}

	// Strip the 8-symbol (40-bit) checksum before converting 5-bit groups to bytes.
	payload5 := data5[:len(data5)-8]
	raw, err := convert5To8Bits(payload5)
	if err != nil {
		return nil, fmt.Errorf("invalid CashAddr payload padding: %w", err)
	}
	if len(raw) < 2 {
		return nil, errors.New("CashAddr payload too short")
	}

	version := raw[0]
	if version&0x80 != 0 {
		return nil, errors.New("CashAddr version MSB must be 0")
	}
	addrType := (version >> 3) & 0x0f
	sizeCode := version & 0x07
	expectedHashLen := cashAddrSizeByCode[sizeCode]
	hash := raw[1:]
	if len(hash) != expectedHashLen {
		return nil, fmt.Errorf("CashAddr hash length %d does not match version size %d", len(hash), expectedHashLen)
	}

	switch {
	case addrType == 0 && len(hash) == 20:
		return p2pkhScript(hash), nil
	case addrType == 1 && len(hash) == 20:
		return p2sh20Script(hash), nil
	case addrType == 1 && len(hash) == 32:
		return p2sh32Script(hash), nil
	default:
		return nil, fmt.Errorf("unsupported CashAddr type %d with %d-byte hash", addrType, len(hash))
	}
}

func checkNoMixedCase(s string) error {
	hasUpper, hasLower := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
		} else if c >= 'a' && c <= 'z' {
			hasLower = true
		}
	}
	if hasUpper && hasLower {
		return errors.New("mixed-case CashAddr is invalid")
	}
	return nil
}

func cashAddrPolymod(prefix string, data5 []byte) uint64 {
	c := uint64(1)
	step := func(d byte) {
		c0 := c >> 35
		c = ((c & 0x07ffffffff) << 5) ^ uint64(d)
		if c0&0x01 != 0 {
			c ^= 0x98f2bc8e61
		}
		if c0&0x02 != 0 {
			c ^= 0x79b76d99e2
		}
		if c0&0x04 != 0 {
			c ^= 0xf33e5fb3c4
		}
		if c0&0x08 != 0 {
			c ^= 0xae2eabe2a8
		}
		if c0&0x10 != 0 {
			c ^= 0x1e4f43e470
		}
	}

	for i := 0; i < len(prefix); i++ {
		step(prefix[i] & 0x1f)
	}
	step(0)
	for _, d := range data5 {
		step(d)
	}
	return c ^ 1
}

func convert5To8Bits(data5 []byte) ([]byte, error) {
	acc := uint32(0)
	bits := 0
	out := make([]byte, 0, len(data5)*5/8)
	for _, v := range data5 {
		if v >= 32 {
			return nil, errors.New("5-bit value out of range")
		}
		acc = (acc << 5) | uint32(v)
		bits += 5
		for bits >= 8 {
			bits -= 8
			out = append(out, byte((acc>>bits)&0xff))
		}
	}
	if bits >= 5 || (acc&((1<<bits)-1)) != 0 {
		return nil, errors.New("non-zero padding bits")
	}
	return out, nil
}

func decodeLegacyBase58Check(addr string, net Network) ([]byte, error) {
	decoded, err := decodeBase58(addr)
	if err != nil {
		return nil, err
	}
	if len(decoded) != 25 {
		return nil, fmt.Errorf("legacy address must decode to 25 bytes, got %d", len(decoded))
	}
	payload := decoded[:21]
	checksum := decoded[21:]
	h1 := sha256.Sum256(payload)
	h2 := sha256.Sum256(h1[:])
	if h2[0] != checksum[0] || h2[1] != checksum[1] || h2[2] != checksum[2] || h2[3] != checksum[3] {
		return nil, errors.New("invalid legacy Base58Check checksum")
	}

	ver := payload[0]
	hash := payload[1:21]

	switch net {
	case NetworkMainnet:
		switch ver {
		case 0x00:
			return p2pkhScript(hash), nil
		case 0x05:
			return p2sh20Script(hash), nil
		default:
			return nil, fmt.Errorf("legacy address version 0x%02x does not match network %s", ver, net)
		}
	case NetworkTestnet4, NetworkChipnet, NetworkRegtest:
		switch ver {
		case 0x6f:
			return p2pkhScript(hash), nil
		case 0xc4:
			return p2sh20Script(hash), nil
		default:
			return nil, fmt.Errorf("legacy address version 0x%02x does not match network %s", ver, net)
		}
	default:
		return nil, fmt.Errorf("unsupported BCH network %q", net)
	}
}

func decodeBase58(s string) ([]byte, error) {
	if s == "" {
		return nil, errors.New("empty Base58 string")
	}
	num := big.NewInt(0)
	base := big.NewInt(58)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 128 || base58RevAlphabet[c] < 0 {
			return nil, fmt.Errorf("invalid Base58 character %q", c)
		}
		num.Mul(num, base)
		num.Add(num, big.NewInt(int64(base58RevAlphabet[c])))
	}
	raw := num.Bytes()
	leadingZeros := 0
	for i := 0; i < len(s) && s[i] == '1'; i++ {
		leadingZeros++
	}
	out := make([]byte, leadingZeros+len(raw))
	copy(out[leadingZeros:], raw)
	return out, nil
}

func p2pkhScript(hash20 []byte) []byte {
	s := make([]byte, 25)
	s[0] = 0x76 // OP_DUP
	s[1] = 0xa9 // OP_HASH160
	s[2] = 0x14 // Push 20 bytes
	copy(s[3:23], hash20)
	s[23] = 0x88 // OP_EQUALVERIFY
	s[24] = 0xac // OP_CHECKSIG
	return s
}

func p2sh20Script(hash20 []byte) []byte {
	s := make([]byte, 23)
	s[0] = 0xa9 // OP_HASH160
	s[1] = 0x14 // Push 20 bytes
	copy(s[2:22], hash20)
	s[22] = 0x87 // OP_EQUAL
	return s
}

func p2sh32Script(hash32 []byte) []byte {
	s := make([]byte, 35)
	s[0] = 0xaa // OP_HASH256
	s[1] = 0x20 // Push 32 bytes
	copy(s[2:34], hash32)
	s[34] = 0x87 // OP_EQUAL
	return s
}
