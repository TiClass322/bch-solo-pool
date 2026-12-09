package bch

import (
	"math"
	"math/big"
	"testing"
)

func TestGenesisAndBlock1HeaderVectors(t *testing.T) {
	genesisMerkle, err := DisplayHexToInternal("4a5e1e4baab89f3a32518a88c31bc87f618f76673e2cc77ab2127b7afdeda33b")
	if err != nil {
		t.Fatal(err)
	}
	genesis := BlockHeader{
		Version:    1,
		PrevBlock:  [32]byte{},
		MerkleRoot: genesisMerkle,
		Timestamp:  1231006505,
		Bits:       0x1d00ffff,
		Nonce:      2083236893,
	}
	wantGenesisHash := "000000000019d6689c085ae165831e934ff763ae46a2a6c172b3f1b60a8ce26f"
	gotGenesisHash := genesis.Hash()
	if got := HashToDisplayHex(gotGenesisHash); got != wantGenesisHash {
		t.Fatalf("genesis hash=%s, want %s", got, wantGenesisHash)
	}
	if !MeetsTarget(gotGenesisHash, CompactToBig(genesis.Bits)) {
		t.Fatal("genesis header should meet its target")
	}

	// Stratum prevhash round-trip using genesis hash as prevblock for block #1.
	stratumPrev, err := FormatStratumPrevHash(wantGenesisHash)
	if err != nil {
		t.Fatal(err)
	}
	parsedPrev, err := ParseStratumPrevHash(stratumPrev)
	if err != nil {
		t.Fatal(err)
	}
	wantPrevInternal, err := DisplayHexToInternal(wantGenesisHash)
	if err != nil {
		t.Fatal(err)
	}
	if parsedPrev != wantPrevInternal {
		t.Fatalf("stratum prevhash round-trip mismatch: got %x, want %x", parsedPrev, wantPrevInternal)
	}

	b1Merkle, err := DisplayHexToInternal("0e3e2357e806b6cdb1f70b54c3a3a17b6714ee1f0e68bebb44a74b1efd512098")
	if err != nil {
		t.Fatal(err)
	}
	block1 := BlockHeader{
		Version:    1,
		PrevBlock:  parsedPrev,
		MerkleRoot: b1Merkle,
		Timestamp:  1231469665,
		Bits:       0x1d00ffff,
		Nonce:      2573394689,
	}
	wantBlock1Hash := "00000000839a8e6886ab5951d76f411475428afc90947ee320161bbf18eb6048"
	b1Hash := block1.Hash()
	if got := HashToDisplayHex(b1Hash); got != wantBlock1Hash {
		t.Fatalf("block1 hash=%s, want %s", got, wantBlock1Hash)
	}
	if !MeetsTarget(b1Hash, CompactToBig(block1.Bits)) {
		t.Fatal("block1 header should meet its target")
	}

	// Wrong nonce should fail MeetsTarget (nearly all nonces fail 0x1d00ffff).
	badBlock1 := block1
	badBlock1.Nonce = 12345
	if MeetsTarget(badBlock1.Hash(), CompactToBig(badBlock1.Bits)) {
		t.Fatal("wrong nonce unexpectedly met diff-1 target")
	}
}

func TestCompactAndDifficultyMath(t *testing.T) {
	diff1 := CompactToBig(0x1d00ffff)
	wantDiff1, ok := new(big.Int).SetString("00000000ffff0000000000000000000000000000000000000000000000000000", 16)
	if !ok {
		t.Fatal("failed to parse diff1 hex")
	}
	if diff1.Cmp(wantDiff1) != 0 {
		t.Fatalf("CompactToBig(0x1d00ffff)=%x, want %x", diff1, wantDiff1)
	}

	regtestTarget := CompactToBig(0x207fffff)
	wantRegtest, _ := new(big.Int).SetString("7fffff0000000000000000000000000000000000000000000000000000000000", 16)
	if regtestTarget.Cmp(wantRegtest) != 0 {
		t.Fatalf("CompactToBig(0x207fffff)=%x, want %x", regtestTarget, wantRegtest)
	}

	// Construct internal hash equal to diff1Target -> difficulty should be ~1.0.
	diff1Bytes := diff1.Bytes()
	var padded [32]byte
	copy(padded[32-len(diff1Bytes):], diff1Bytes)
	var internalDiff1 [32]byte
	copy(internalDiff1[:], ReverseBytes(padded[:]))

	d := HashToDifficulty(internalDiff1)
	if math.Abs(d-1.0) > 1e-9 {
		t.Fatalf("HashToDifficulty(diff1)=%v, want 1.0", d)
	}

	// Zero hash must not panic.
	if got := HashToDifficulty([32]byte{}); got != math.MaxFloat64 {
		t.Fatalf("HashToDifficulty(zero)=%v, want MaxFloat64", got)
	}

	// DifficultyToTarget round-trip at diff 1.
	if gotTarget := DifficultyToTarget(1.0); gotTarget.Cmp(diff1) != 0 {
		t.Fatalf("DifficultyToTarget(1.0)=%x, want %x", gotTarget, diff1)
	}
}
