package bch

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func TestParseNetwork(t *testing.T) {
	tests := []struct {
		in      string
		want    Network
		wantErr bool
	}{
		{"mainnet", NetworkMainnet, false},
		{"  TESTNET4 ", NetworkTestnet4, false},
		{"chipnet", NetworkChipnet, false},
		{"regtest", NetworkRegtest, false},
		{"btc", "", true},
		{"", "", true},
	}
	for _, tc := range tests {
		got, err := ParseNetwork(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseNetwork(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("ParseNetwork(%q)=%q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMatchesNodeChain(t *testing.T) {
	tests := []struct {
		net   Network
		chain string
		want  bool
	}{
		{NetworkMainnet, "main", true},
		{NetworkMainnet, " MAIN ", true},
		{NetworkMainnet, "regtest", false},
		{NetworkTestnet4, "test4", true},
		{NetworkTestnet4, "test", false},
		{NetworkChipnet, "chipnet", true},
		{NetworkRegtest, "regtest", true},
		{NetworkRegtest, "main", false},
		{Network("unknown"), "main", false},
	}
	for _, tc := range tests {
		if got := MatchesNodeChain(tc.net, tc.chain); got != tc.want {
			t.Fatalf("MatchesNodeChain(%q, %q)=%v, want %v", tc.net, tc.chain, got, tc.want)
		}
	}
}

func TestDecodeAddressEquivalenceVectors(t *testing.T) {
	vectors := []struct {
		name     string
		cashAddr string
		legacy   string
	}{
		{
			name:     "P2PKH vector 1",
			cashAddr: "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a",
			legacy:   "1BpEi6DfDAUFd7GtittLSdBeYJvcoaVggu",
		},
		{
			name:     "P2PKH vector 2",
			cashAddr: "bitcoincash:qr95sy3j9xwd2ap32xkykttr4cvcu7as4y0qverfuy",
			legacy:   "1KXrWXciRDZUpQwQmuM1DbwsKDLYAYsVLR",
		},
		{
			name:     "P2SH vector 1",
			cashAddr: "bitcoincash:ppm2qsznhks23z7629mms6s4cwef74vcwvn0h829pq",
			legacy:   "3CWFddi6m4ndiGyKqzYvsFYagqDLPVMTzC",
		},
	}

	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			s1, err := DecodeAddressToScriptPubKey(tc.cashAddr, NetworkMainnet)
			if err != nil {
				t.Fatalf("cashAddr decode failed: %v", err)
			}
			s2, err := DecodeAddressToScriptPubKey(tc.legacy, NetworkMainnet)
			if err != nil {
				t.Fatalf("legacy decode failed: %v", err)
			}
			if !bytes.Equal(s1, s2) {
				t.Fatalf("script mismatch: cash=%x legacy=%x", s1, s2)
			}
		})
	}
}

func TestDecodeAddressCrossNetworkVectors(t *testing.T) {
	wantHash, err := hex.DecodeString("fc916f213a3d7f1369313d5fa30f6168f9446a2d")
	if err != nil {
		t.Fatal(err)
	}
	wantScript := p2pkhScript(wantHash)

	tests := []struct {
		net  Network
		addr string
	}{
		{NetworkMainnet, "bitcoincash:qr7fzmep8g7h7ymfxy74lgc0v950j3r2959lhtxxsl"},
		{NetworkTestnet4, "bchtest:qr7fzmep8g7h7ymfxy74lgc0v950j3r295pdnvy3hr"},
		{NetworkChipnet, "bchtest:qr7fzmep8g7h7ymfxy74lgc0v950j3r295pdnvy3hr"},
		{NetworkRegtest, "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59"},
		{NetworkRegtest, "qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59"},
		{NetworkMainnet, "BITCOINCASH:QR7FZMEP8G7H7YMFXY74LGC0V950J3R2959LHTXXSL"},
		{NetworkMainnet, "QR7FZMEP8G7H7YMFXY74LGC0V950J3R2959LHTXXSL"},
		{NetworkRegtest, "QR7FZMEP8G7H7YMFXY74LGC0V950J3R295M39D8Z59"},
	}

	for _, tc := range tests {
		got, err := DecodeAddressToScriptPubKey(tc.addr, tc.net)
		if err != nil {
			t.Fatalf("Decode(%q, %s) failed: %v", tc.addr, tc.net, err)
		}
		if !bytes.Equal(got, wantScript) {
			t.Fatalf("Decode(%q, %s)=%x, want %x", tc.addr, tc.net, got, wantScript)
		}
	}
}

func TestDecodeAddressP2SH32(t *testing.T) {
	hash32, err := hex.DecodeString("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	// Type 1 (P2SH) << 3 = 0x08, size code 3 (32 bytes) -> version 0x0b.
	addr := encodeCashAddrForTest("bitcoincash", 0x0b, hash32)
	got, err := DecodeAddressToScriptPubKey(addr, NetworkMainnet)
	if err != nil {
		t.Fatalf("P2SH-32 decode failed: %v", err)
	}
	want := p2sh32Script(hash32)
	if !bytes.Equal(got, want) {
		t.Fatalf("P2SH-32 script=%x, want %x", got, want)
	}
}

func TestDecodeAddressErrors(t *testing.T) {
	badCases := []struct {
		name string
		addr string
		net  Network
	}{
		{"empty", "", NetworkMainnet},
		{"garbage", "not-an-address", NetworkMainnet},
		{"wrong network prefix", "bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", NetworkMainnet},
		{"corrupted checksum", "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6p", NetworkMainnet},
		{"mixed case", "bitcoincash:Qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a", NetworkMainnet},
		{"mixed case prefixless", "Qr7fzmep8g7h7ymfxy74lgc0v950j3r2959lhtxxsl", NetworkMainnet},
		{"legacy mainnet on regtest", "1BpEi6DfDAUFd7GtittLSdBeYJvcoaVggu", NetworkRegtest},
		{"legacy corrupted checksum", "1BpEi6DfDAUFd7GtittLSdBeYJvcoaVggv", NetworkMainnet},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeAddressToScriptPubKey(tc.addr, tc.net); err == nil {
				t.Fatalf("expected error for %s (%q), got nil", tc.name, tc.addr)
			}
		})
	}
}

func encodeCashAddrForTest(prefix string, versionByte byte, hash []byte) string {
	raw := append([]byte{versionByte}, hash...)
	var data5 []byte
	acc := uint32(0)
	bits := 0
	for _, b := range raw {
		acc = (acc << 8) | uint32(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			data5 = append(data5, byte((acc>>bits)&0x1f))
		}
	}
	if bits > 0 {
		data5 = append(data5, byte((acc<<(5-bits))&0x1f))
	}
	withZeroChecksum := append(append([]byte(nil), data5...), make([]byte, 8)...)
	mod := cashAddrPolymod(prefix, withZeroChecksum)
	for i := 0; i < 8; i++ {
		withZeroChecksum[len(data5)+i] = byte((mod >> (5 * (7 - i))) & 0x1f)
	}
	var sb strings.Builder
	sb.WriteString(prefix)
	sb.WriteByte(':')
	for _, d := range withZeroChecksum {
		sb.WriteByte(cashAddrAlphabet[d])
	}
	return sb.String()
}
