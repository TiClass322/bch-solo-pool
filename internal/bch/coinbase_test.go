package bch

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

func TestEncodeBIP34Height(t *testing.T) {
	vectors := []struct {
		height  int64
		wantHex string
	}{
		{0, "00"},
		{1, "51"},
		{16, "60"},
		{17, "0111"},
		{127, "017f"},
		{128, "028000"},
		{500, "02f401"},
		{32768, "03008000"},
		{850000, "0350f80c"},
	}

	for _, tc := range vectors {
		got, err := EncodeBIP34Height(tc.height)
		if err != nil {
			t.Fatalf("EncodeBIP34Height(%d) unexpected err: %v", tc.height, err)
		}
		if gotHex := hex.EncodeToString(got); gotHex != tc.wantHex {
			t.Fatalf("EncodeBIP34Height(%d) = %s, want %s", tc.height, gotHex, tc.wantHex)
		}
	}

	if _, err := EncodeBIP34Height(-1); err == nil {
		t.Fatal("expected error for negative height")
	}
}

func TestBuildAndAssembleCoinbase(t *testing.T) {
	spk, err := DecodeAddressToScriptPubKey("bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", NetworkRegtest)
	if err != nil {
		t.Fatal(err)
	}

	heights := []int64{1, 16, 17, 501, 850000}
	for _, h := range heights {
		coinb1, coinb2, err := BuildCoinbaseParts(CoinbaseParams{
			Height:          h,
			ValueSatoshis:   312500000,
			ScriptPubKey:    spk,
			Tag:             []byte("/bch-solo-pool/"),
			ExtraNonce1Size: 4,
			ExtraNonce2Size: 4,
		})
		if err != nil {
			t.Fatalf("BuildCoinbaseParts(height=%d) failed: %v", h, err)
		}

		en1 := []byte{0x01, 0x02, 0x03, 0x04}
		en2 := []byte{0xaa, 0xbb, 0xcc, 0xdd}
		tx := AssembleCoinbase(coinb1, en1, en2, coinb2)

		if len(tx) < MinBCHTxSize {
			t.Fatalf("coinbase tx len %d < min %d", len(tx), MinBCHTxSize)
		}
		// Version == 1 LE.
		if ver := binary.LittleEndian.Uint32(tx[:4]); ver != 1 {
			t.Fatalf("tx version=%d, want 1", ver)
		}
		// No SegWit marker (tx[4] must be vin count = 1, not 0x00).
		if tx[4] != 0x01 {
			t.Fatalf("expected vin count 0x01 (non-SegWit), got 0x%02x", tx[4])
		}
		// scriptSig length at offset 41 (4 ver + 1 vin + 32 prevhash + 4 previdx).
		scriptLen := int(tx[41])
		if scriptLen < MinCoinbaseScriptSigLen || scriptLen > MaxCoinbaseScriptSigLen {
			t.Fatalf("scriptSig length %d out of [%d..%d]", scriptLen, MinCoinbaseScriptSigLen, MaxCoinbaseScriptSigLen)
		}
		// Verify BIP34 height prefix at start of scriptSig.
		wantHeightBytes, _ := EncodeBIP34Height(h)
		if !bytes.HasPrefix(tx[42:], wantHeightBytes) {
			t.Fatalf("scriptSig does not start with BIP34 height bytes %x", wantHeightBytes)
		}
		// Verify output count = 1, exact LE satoshis, and scriptPubKey.
		afterScript := 42 + scriptLen
		if !bytes.Equal(tx[afterScript:afterScript+4], []byte{0xff, 0xff, 0xff, 0xff}) {
			t.Fatalf("unexpected sequence bytes: %x", tx[afterScript:afterScript+4])
		}
		outCountOffset := afterScript + 4
		if tx[outCountOffset] != 0x01 {
			t.Fatalf("expected 1 output (no witness commitment), got %d", tx[outCountOffset])
		}
		valOffset := outCountOffset + 1
		if val := binary.LittleEndian.Uint64(tx[valOffset : valOffset+8]); val != 312500000 {
			t.Fatalf("coinbase value=%d, want 312500000", val)
		}
		spkLenOffset := valOffset + 8
		if int(tx[spkLenOffset]) != len(spk) {
			t.Fatalf("spk len=%d, want %d", tx[spkLenOffset], len(spk))
		}
		if !bytes.Equal(tx[spkLenOffset+1:spkLenOffset+1+len(spk)], spk) {
			t.Fatal("scriptPubKey mismatch in coinbase")
		}
	}
}

func TestBuildCoinbaseMinimumSizePaddingAndTagRejection(t *testing.T) {
	// Tiny scriptPubKey (e.g. OP_TRUE = 1 byte) + minimal extra nonces would be < 65 bytes without padding.
	coinb1, coinb2, err := BuildCoinbaseParts(CoinbaseParams{
		Height:          1,
		ValueSatoshis:   5000000000,
		ScriptPubKey:    []byte{0x51},
		ExtraNonce1Size: 1,
		ExtraNonce2Size: 1,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tx := AssembleCoinbase(coinb1, []byte{0x01}, []byte{0x02}, coinb2)
	if len(tx) < MinBCHTxSize {
		t.Fatalf("expected padded coinbase >= %d bytes, got %d", MinBCHTxSize, len(tx))
	}

	// Oversized tag pushing scriptSig over 100 bytes must be rejected.
	_, _, err = BuildCoinbaseParts(CoinbaseParams{
		Height:          850000,
		ValueSatoshis:   312500000,
		ScriptPubKey:    []byte{0x51},
		Tag:             bytes.Repeat([]byte("A"), 95),
		ExtraNonce1Size: 4,
		ExtraNonce2Size: 4,
	})
	if err == nil {
		t.Fatal("expected error for oversized coinbase scriptSig")
	}
}
