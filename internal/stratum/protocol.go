package stratum

import "encoding/json"

const (
	// DefaultVersionRollingMask enables BIP320 general-purpose version bits (13..28).
	DefaultVersionRollingMask uint32 = 0x1fffe000

	// MaxLineBytes bounds incoming JSON-RPC line size to defend against Slowloris/OOM.
	MaxLineBytes = 4096
)

// Standard Stratum v1 error codes.
const (
	ErrCodeOther          = 20
	ErrCodeStaleJob       = 21
	ErrCodeDuplicateShare = 22
	ErrCodeLowDifficulty  = 23
	ErrCodeUnauthorized   = 24
	ErrCodeNotSubscribed  = 25
)

type rpcIncoming struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

type rpcResponse struct {
	ID     json.RawMessage `json:"id"`
	Result any             `json:"result"`
	Error  any             `json:"error"`
}

type rpcNotification struct {
	ID     any    `json:"id"`
	Method string `json:"method"`
	Params []any  `json:"params"`
}

func stratumErr(code int, msg string) []any {
	return []any{code, msg, nil}
}
