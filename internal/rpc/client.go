package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

const maxRPCResponseBytes = 128 << 20 // 128 MiB cap for large BCH block templates

// BCHNClient communicates with Bitcoin Cash Node via JSON-RPC 1.0 over HTTP.
type BCHNClient struct {
	endpoint       string
	user           string
	pass           string
	httpClient     *http.Client
	longPollClient *http.Client
	reqID          atomic.Uint64
}

// NewBCHNClient constructs a JSON-RPC client for BCHN.
// If httpClient is nil, sensible timeouts are configured for standard and long-poll calls.
func NewBCHNClient(endpoint, user, pass string, httpClient *http.Client) *BCHNClient {
	stdClient := httpClient
	if stdClient == nil {
		stdClient = &http.Client{Timeout: 15 * time.Second}
	}
	lpClient := httpClient
	if lpClient == nil {
		lpClient = &http.Client{Timeout: 90 * time.Second}
	}
	return &BCHNClient{
		endpoint:       endpoint,
		user:           user,
		pass:           pass,
		httpClient:     stdClient,
		longPollClient: lpClient,
	}
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
	ID     json.RawMessage `json:"id"`
}

// GetBlockTemplate calls BCHN getblocktemplate without any SegWit rule.
func (c *BCHNClient) GetBlockTemplate(ctx context.Context, longPollID string) (*BlockTemplate, error) {
	reqObj := map[string]any{
		"capabilities": []string{"longpoll", "coinbasevalue"},
		"rules":        []string{}, // BCH does not use SegWit
	}
	client := c.httpClient
	if longPollID != "" {
		reqObj["longpollid"] = longPollID
		client = c.longPollClient
	}

	raw, err := c.call(ctx, client, "getblocktemplate", []any{reqObj})
	if err != nil {
		return nil, err
	}

	var tpl BlockTemplate
	if err := json.Unmarshal(raw, &tpl); err != nil {
		return nil, fmt.Errorf("decode getblocktemplate result: %w", err)
	}
	return &tpl, nil
}

// SubmitBlock submits a hex-encoded full block to BCHN.
// Per Bitcoin/BCHN RPC semantics, result == null means accepted; any string is a rejection reason.
func (c *BCHNClient) SubmitBlock(ctx context.Context, blockHex string) error {
	raw, err := c.call(ctx, c.httpClient, "submitblock", []any{blockHex})
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var reason string
	if err := json.Unmarshal(trimmed, &reason); err == nil {
		return fmt.Errorf("submitblock rejected: %s", reason)
	}
	return fmt.Errorf("submitblock rejected: %s", string(trimmed))
}

// GetBlockchainInfo fetches chain height, sync status, and network difficulty.
func (c *BCHNClient) GetBlockchainInfo(ctx context.Context) (*BlockchainInfo, error) {
	raw, err := c.call(ctx, c.httpClient, "getblockchaininfo", []any{})
	if err != nil {
		return nil, err
	}
	var info BlockchainInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("decode getblockchaininfo result: %w", err)
	}
	return &info, nil
}

func (c *BCHNClient) call(ctx context.Context, client *http.Client, method string, params []any) (json.RawMessage, error) {
	id := c.reqID.Add(1)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "1.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal %s request: %w", method, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build %s HTTP request: %w", method, sanitizeNetError(err))
	}
	req.Header.Set("Content-Type", "application/json")
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}

	resp, err := client.Do(req)
	if err != nil {
		// Never embed credentials or raw URL details that might include auth info.
		return nil, fmt.Errorf("rpc %s transport error: %w", method, sanitizeNetError(err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRPCResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", method, err)
	}

	var rpcResp rpcResponse
	if len(body) > 0 {
		_ = json.Unmarshal(body, &rpcResp)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("rpc %s error (%d): %s", method, rpcResp.Error.Code, rpcResp.Error.Message)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rpc %s HTTP status %d", method, resp.StatusCode)
	}
	if len(rpcResp.Result) == 0 && len(body) > 0 {
		return nil, fmt.Errorf("rpc %s returned invalid JSON", method)
	}
	return rpcResp.Result, nil
}

func sanitizeNetError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	var unwrapped interface{ Unwrap() error }
	if errors.As(err, &unwrapped) {
		if inner := unwrapped.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}
