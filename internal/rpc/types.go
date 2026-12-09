package rpc

import "context"

// NodeClient abstracts Bitcoin Cash Node (BCHN) JSON-RPC operations.
type NodeClient interface {
	GetBlockTemplate(ctx context.Context, longPollID string) (*BlockTemplate, error)
	SubmitBlock(ctx context.Context, blockHex string) error
	GetBlockchainInfo(ctx context.Context) (*BlockchainInfo, error)
}

// BlockTemplate models the subset of BCHN getblocktemplate fields used by the pool.
type BlockTemplate struct {
	Version           uint32       `json:"version"`
	PreviousBlockHash string       `json:"previousblockhash"`
	Transactions      []TemplateTx `json:"transactions"`
	CoinbaseAux       CoinbaseAux  `json:"coinbaseaux"`
	CoinbaseValue     int64        `json:"coinbasevalue"`
	LongPollID        string       `json:"longpollid"`
	Target            string       `json:"target"`
	MinTime           uint32       `json:"mintime"`
	CurTime           uint32       `json:"curtime"`
	Bits              string       `json:"bits"`
	Height            int64        `json:"height"`
}

// TemplateTx represents one non-coinbase transaction from getblocktemplate.
// BCHN orders these in canonical transaction order (CTOR), which must be preserved.
type TemplateTx struct {
	Data   string `json:"data"`
	TxID   string `json:"txid"`
	Hash   string `json:"hash"`
	Fee    int64  `json:"fee"`
	SigOps int    `json:"sigops"`
}

// CoinbaseAux holds optional auxiliary coinbase scriptSig flags from the node.
type CoinbaseAux struct {
	Flags string `json:"flags"`
}

// BlockchainInfo models the subset of BCHN getblockchaininfo fields used for telemetry.
type BlockchainInfo struct {
	Chain                string  `json:"chain"`
	Blocks               int64   `json:"blocks"`
	Headers              int64   `json:"headers"`
	BestBlockHash        string  `json:"bestblockhash"`
	Difficulty           float64 `json:"difficulty"`
	Pruned               bool    `json:"pruned"`
	VerificationProgress float64 `json:"verificationprogress"`
}
