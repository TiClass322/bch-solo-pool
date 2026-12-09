package rpc

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/go-zeromq/zmq4"
)

func TestBCHNClientGetBlockTemplateRulesNoSegWit(t *testing.T) {
	var capturedBody map[string]any
	var capturedAuth string

	mock := NewMockNode(MockNodeConfig{
		StartHeight:   501,
		Bits:          0x207fffff,
		CoinbaseValue: 312500000,
		Chain:         "regtest",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			capturedBody = body
		}
		// Re-encode body via mock handler: simpler to inspect via custom wrapper
		raw, _ := json.Marshal(body)
		r2, _ := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), strings.NewReader(string(raw)))
		r2.Header = r.Header
		mock.HTTPHandler().ServeHTTP(w, r2)
	}))
	defer srv.Close()

	client := NewBCHNClient(srv.URL, "rpcuser", "supersecretpass", nil)

	tpl, err := client.GetBlockTemplate(context.Background(), "")
	if err != nil {
		t.Fatalf("GetBlockTemplate failed: %v", err)
	}
	if tpl.Height != 501 {
		t.Fatalf("expected height 501, got %d", tpl.Height)
	}
	if tpl.CoinbaseValue != 312500000 {
		t.Fatalf("expected coinbasevalue 312500000, got %d", tpl.CoinbaseValue)
	}
	if !strings.HasPrefix(capturedAuth, "Basic ") {
		t.Fatalf("expected Basic auth header, got %q", capturedAuth)
	}

	params, ok := capturedBody["params"].([]any)
	if !ok || len(params) != 1 {
		t.Fatalf("expected 1 params object, got %#v", capturedBody["params"])
	}
	reqObj, ok := params[0].(map[string]any)
	if !ok {
		t.Fatalf("expected params[0] object, got %T", params[0])
	}
	rules, ok := reqObj["rules"].([]any)
	if !ok || len(rules) != 0 {
		t.Fatalf("expected empty rules (no segwit), got %#v", reqObj["rules"])
	}

	info, err := client.GetBlockchainInfo(context.Background())
	if err != nil {
		t.Fatalf("GetBlockchainInfo failed: %v", err)
	}
	if info.Chain != "regtest" || info.Blocks != 500 {
		t.Fatalf("unexpected blockchain info: %+v", info)
	}
}

func TestBCHNClientLongPollWakesOnNewTip(t *testing.T) {
	mock := NewMockNode(MockNodeConfig{StartHeight: 501, Bits: 0x207fffff})
	srv := httptest.NewServer(mock.HTTPHandler())
	defer srv.Close()

	client := NewBCHNClient(srv.URL, "", "", nil)

	first, err := client.GetBlockTemplate(context.Background(), "")
	if err != nil {
		t.Fatalf("initial GetBlockTemplate failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	go func() {
		time.Sleep(80 * time.Millisecond)
		mock.InjectNewTip()
	}()

	second, err := client.GetBlockTemplate(ctx, first.LongPollID)
	if err != nil {
		t.Fatalf("longpoll GetBlockTemplate failed: %v", err)
	}
	if second.Height != first.Height+1 {
		t.Fatalf("expected height %d after InjectNewTip, got %d", first.Height+1, second.Height)
	}
	if second.PreviousBlockHash == first.PreviousBlockHash {
		t.Fatalf("expected new previousblockhash after InjectNewTip")
	}
}

func TestBCHNClientSubmitBlockAndSecretRedaction(t *testing.T) {
	mock := NewMockNode(MockNodeConfig{StartHeight: 501, Bits: 0x207fffff})
	srv := httptest.NewServer(mock.HTTPHandler())
	defer srv.Close()

	client := NewBCHNClient(srv.URL, "alice", "top_secret_rpc_pass", nil)

	// Mine a valid block directly from template
	tpl, err := client.GetBlockTemplate(context.Background(), "")
	if err != nil {
		t.Fatalf("GetBlockTemplate failed: %v", err)
	}
	spk, err := bch.DecodeAddressToScriptPubKey("bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", bch.NetworkRegtest)
	if err != nil {
		t.Fatalf("DecodeAddressToScriptPubKey failed: %v", err)
	}
	coinb1, coinb2, err := bch.BuildCoinbaseParts(bch.CoinbaseParams{
		Height:          tpl.Height,
		ValueSatoshis:   tpl.CoinbaseValue,
		ScriptPubKey:    spk,
		Tag:             []byte("/test/"),
		ExtraNonce1Size: 4,
		ExtraNonce2Size: 4,
	})
	if err != nil {
		t.Fatalf("BuildCoinbaseParts failed: %v", err)
	}
	cb := bch.AssembleCoinbase(coinb1, []byte{1, 2, 3, 4}, []byte{0, 0, 0, 0}, coinb2)
	cbHash := bch.DoubleSHA256(cb)
	prev, _ := bch.DisplayHexToInternal(tpl.PreviousBlockHash)
	bitsU64, _ := hexToUint32(tpl.Bits)
	target := bch.CompactToBig(bitsU64)

	hdr := bch.BlockHeader{
		Version:    tpl.Version,
		PrevBlock:  prev,
		MerkleRoot: cbHash,
		Timestamp:  tpl.CurTime,
		Bits:       bitsU64,
	}
	for nonce := uint32(0); ; nonce++ {
		hdr.Nonce = nonce
		if bch.MeetsTarget(hdr.Hash(), target) {
			break
		}
	}

	rawBlock := bch.SerializeFullBlock(hdr, cb, nil)
	if err := client.SubmitBlock(context.Background(), hex.EncodeToString(rawBlock)); err != nil {
		t.Fatalf("SubmitBlock valid block failed: %v", err)
	}
	if len(mock.AcceptedBlocks()) != 1 {
		t.Fatalf("expected 1 accepted block, got %d", len(mock.AcceptedBlocks()))
	}

	// Rejection reason from node must become an error
	mock.SetRejectNext("bad-cb-height")
	err = client.SubmitBlock(context.Background(), hex.EncodeToString(rawBlock))
	if err == nil || !strings.Contains(err.Error(), "bad-cb-height") {
		t.Fatalf("expected bad-cb-height error, got %v", err)
	}

	// Ensure RPC error never leaks password
	badClient := NewBCHNClient("http://127.0.0.1:1", "alice", "top_secret_rpc_pass", nil)
	_, err = badClient.GetBlockchainInfo(context.Background())
	if err == nil {
		t.Fatalf("expected connection error")
	}
	if strings.Contains(err.Error(), "top_secret_rpc_pass") {
		t.Fatalf("RPC error leaked password: %v", err)
	}

	malformedURLClient := NewBCHNClient("http://alice:top_secret_rpc_pass@bad host:8332", "alice", "top_secret_rpc_pass", nil)
	_, err = malformedURLClient.GetBlockchainInfo(context.Background())
	if err == nil {
		t.Fatalf("expected request build error for malformed RPC URL")
	}
	if strings.Contains(err.Error(), "top_secret_rpc_pass") {
		t.Fatalf("malformed RPC URL error leaked password: %v", err)
	}
}

func TestZMQWatcherReceivesHashBlock(t *testing.T) {
	// Find free ephemeral port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pub := zmq4.NewPub(ctx)
	defer pub.Close()
	if err := pub.Listen("tcp://" + addr); err != nil {
		t.Fatalf("zmq pub listen: %v", err)
	}

	got := make(chan string, 1)
	watcher := NewZMQWatcher("tcp://"+addr, nil)
	go watcher.Run(ctx, func(hashDisplayHex string) {
		select {
		case got <- hashDisplayHex:
		default:
		}
	})

	expectedDisplay := "000000000019d6689c085ae165831e934ff763ae46a2a6c172b3f1b60a8ce26f"
	// BCHN zmqpubhashblock sends the 32-byte block hash in big-endian display order.
	displayBytes, err := hex.DecodeString(expectedDisplay)
	if err != nil {
		t.Fatalf("hex.DecodeString: %v", err)
	}
	var seq [4]byte
	binary.LittleEndian.PutUint32(seq[:], 1)

	// Publish periodically until watcher subscribes and receives it
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case h := <-got:
			if h != expectedDisplay {
				t.Fatalf("expected hash %s, got %s", expectedDisplay, h)
			}
			return
		case <-ticker.C:
			_ = pub.Send(zmq4.NewMsgFrom([]byte("hashblock"), displayBytes, seq[:]))
		case <-ctx.Done():
			t.Fatalf("timed out waiting for ZMQ hashblock notification")
		}
	}
}

func hexToUint32(s string) (uint32, error) {
	b, err := hex.DecodeString(s)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b), nil
}
