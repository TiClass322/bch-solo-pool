package bch

import "crypto/sha256"

// DoubleSHA256 computes SHA256(SHA256(data)).
func DoubleSHA256(data []byte) [32]byte {
	first := sha256.Sum256(data)
	return sha256.Sum256(first[:])
}

// BuildStratumMerkleBranches computes the Stratum v1 merkle_branch list for a block
// whose non-coinbase transaction hashes (in internal byte order, preserving BCH CTOR order)
// are txHashesInternal.
func BuildStratumMerkleBranches(txHashesInternal [][32]byte) [][32]byte {
	if len(txHashesInternal) == 0 {
		return nil
	}

	var branches [][32]byte
	// Non-coinbase slice corresponds to indices [1..] of the full transaction row,
	// where index 0 is always the coinbase subtree.
	nonCoinbase := make([][32]byte, len(txHashesInternal))
	copy(nonCoinbase, txHashesInternal)

	for len(nonCoinbase) > 0 {
		branches = append(branches, nonCoinbase[0])
		rem := nonCoinbase[1:]
		if len(rem) == 0 {
			break
		}
		if len(rem)%2 == 1 {
			rem = append(rem, rem[len(rem)-1])
		}
		next := make([][32]byte, 0, len(rem)/2)
		for i := 0; i < len(rem); i += 2 {
			next = append(next, hashPair(rem[i], rem[i+1]))
		}
		nonCoinbase = next
	}
	return branches
}

// ComputeMerkleRootFromBranches reconstructs the 32-byte Merkle root (internal byte order)
// from a coinbase txid and Stratum v1 merkle branches.
func ComputeMerkleRootFromBranches(coinbaseHash [32]byte, branches [][32]byte) [32]byte {
	cur := coinbaseHash
	for _, b := range branches {
		cur = hashPair(cur, b)
	}
	return cur
}

// ComputeFullMerkleRoot computes the Bitcoin/BCH Merkle root directly from all transaction
// hashes in internal byte order (index 0 = coinbase).
func ComputeFullMerkleRoot(allTxHashes [][32]byte) [32]byte {
	if len(allTxHashes) == 0 {
		return [32]byte{}
	}
	row := make([][32]byte, len(allTxHashes))
	copy(row, allTxHashes)

	for len(row) > 1 {
		if len(row)%2 == 1 {
			row = append(row, row[len(row)-1])
		}
		next := make([][32]byte, 0, len(row)/2)
		for i := 0; i < len(row); i += 2 {
			next = append(next, hashPair(row[i], row[i+1]))
		}
		row = next
	}
	return row[0]
}

func hashPair(left, right [32]byte) [32]byte {
	var buf [64]byte
	copy(buf[:32], left[:])
	copy(buf[32:], right[:])
	return DoubleSHA256(buf[:])
}
