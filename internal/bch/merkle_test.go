package bch

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"
)

func TestMerkleBranchesMatchFullTree(t *testing.T) {
	counts := []int{0, 1, 2, 3, 4, 5, 7, 8, 15, 16, 17, 100}
	coinbase := sha256.Sum256([]byte("coinbase-tx"))

	for _, n := range counts {
		nonCoinbase := make([][32]byte, n)
		for i := 0; i < n; i++ {
			nonCoinbase[i] = sha256.Sum256(binary.LittleEndian.AppendUint32(nil, uint32(i+1)))
		}

		branches := BuildStratumMerkleBranches(nonCoinbase)
		gotRoot := ComputeMerkleRootFromBranches(coinbase, branches)

		all := make([][32]byte, 0, 1+n)
		all = append(all, coinbase)
		all = append(all, nonCoinbase...)
		wantRoot := ComputeFullMerkleRoot(all)

		if gotRoot != wantRoot {
			t.Fatalf("merkle root mismatch for N=%d non-coinbase txs: got %x, want %x", n, gotRoot, wantRoot)
		}
	}
}
