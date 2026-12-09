package stratum

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

type dialectConn struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
	notifs []rpcNotification
}

func dialDialectClient(t *testing.T, addr string) *dialectConn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &dialectConn{
		t:      t,
		conn:   c,
		reader: bufio.NewReader(c),
	}
}

func (dc *dialectConn) send(v any) {
	dc.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		dc.t.Fatalf("marshal: %v", err)
	}
	b = append(b, '\n')
	if _, err := dc.conn.Write(b); err != nil {
		dc.t.Fatalf("write: %v", err)
	}
}

func (dc *dialectConn) readResp(wantID string) rpcResponse {
	dc.t.Helper()
	for {
		_ = dc.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := dc.reader.ReadBytes('\n')
		if err != nil {
			dc.t.Fatalf("readResp(%s): %v", wantID, err)
		}
		var probe struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params []any           `json:"params"`
			Result any             `json:"result"`
			Error  any             `json:"error"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			dc.t.Fatalf("unmarshal server frame %q: %v", string(line), err)
		}
		if probe.Method != "" {
			dc.notifs = append(dc.notifs, rpcNotification{
				ID:     probe.ID,
				Method: probe.Method,
				Params: probe.Params,
			})
			continue
		}
		if strings.TrimSpace(string(probe.ID)) == wantID {
			return rpcResponse{
				ID:     probe.ID,
				Result: probe.Result,
				Error:  probe.Error,
			}
		}
	}
}

func (dc *dialectConn) waitNotifyJob() (jobID, prevHex, cb1Hex, cb2Hex string, branches [][32]byte, ver, bits, ntime uint32, ntimeHex string) {
	dc.t.Helper()
	extract := func(n rpcNotification) bool {
		if n.Method != "mining.notify" || len(n.Params) < 9 {
			return false
		}
		jobID, _ = n.Params[0].(string)
		prevHex, _ = n.Params[1].(string)
		cb1Hex, _ = n.Params[2].(string)
		cb2Hex, _ = n.Params[3].(string)
		if rawBr, ok := n.Params[4].([]any); ok {
			branches = make([][32]byte, len(rawBr))
			for i, item := range rawBr {
				b, _ := hex.DecodeString(item.(string))
				copy(branches[i][:], b)
			}
		}
		verHex, _ := n.Params[5].(string)
		bitsHex, _ := n.Params[6].(string)
		ntimeHex, _ = n.Params[7].(string)
		vb, _ := hex.DecodeString(verHex)
		bb, _ := hex.DecodeString(bitsHex)
		nb, _ := hex.DecodeString(ntimeHex)
		ver = binary.BigEndian.Uint32(vb)
		bits = binary.BigEndian.Uint32(bb)
		ntime = binary.BigEndian.Uint32(nb)
		return true
	}

	for _, n := range dc.notifs {
		if extract(n) {
			return
		}
	}
	for {
		_ = dc.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := dc.reader.ReadBytes('\n')
		if err != nil {
			dc.t.Fatalf("waitNotifyJob: %v", err)
		}
		var n rpcNotification
		if err := json.Unmarshal(line, &n); err == nil && extract(n) {
			return
		}
	}
}

func solveBlockFromNotify(t *testing.T, en1Hex, prevHex, cb1Hex, cb2Hex string, branches [][32]byte, baseVer, bits, ntime uint32, vrMask uint32, en2Hex string) (nonceHex, rolledBitsHex string) {
	t.Helper()
	en1, _ := hex.DecodeString(en1Hex)
	en2, _ := hex.DecodeString(en2Hex)
	cb1, _ := hex.DecodeString(cb1Hex)
	cb2, _ := hex.DecodeString(cb2Hex)
	prevInternal, err := bch.ParseStratumPrevHash(prevHex)
	if err != nil {
		t.Fatalf("ParseStratumPrevHash: %v", err)
	}

	cb := bch.AssembleCoinbase(cb1, en1, en2, cb2)
	mr := bch.ComputeMerkleRootFromBranches(bch.DoubleSHA256(cb), branches)
	rolled := uint32(0)
	effVer := baseVer
	if vrMask != 0 {
		// Pick the lowest set bit inside vrMask to exercise non-zero AsicBoost version rolling.
		lowestBit := vrMask & -vrMask
		rolled = lowestBit
		effVer = (baseVer &^ vrMask) | rolled
	}

	target := bch.CompactToBig(bits)
	hdr := bch.BlockHeader{
		Version:    effVer,
		PrevBlock:  prevInternal,
		MerkleRoot: mr,
		Timestamp:  ntime,
		Bits:       bits,
	}
	for n := uint32(0); ; n++ {
		hdr.Nonce = n
		if bch.MeetsTarget(hdr.Hash(), target) {
			return fmt.Sprintf("%08x", n), fmt.Sprintf("%08x", rolled)
		}
	}
}

func TestASICFirmwareDialectsCompatibility(t *testing.T) {
	t.Run("Antminer_cgminer_uppercase_hex_and_AsicBoost", func(t *testing.T) {
		mock, _, srv, _, cancel := startTestPool(t, 0x207fffff, 1e-10)
		defer cancel()

		dc := dialDialectClient(t, srv.Addr().String())
		// Antminer cgminer/bmminer sends uppercase mask + min-bit-count=16 + extranonce.subscribe.
		dc.send(map[string]any{
			"id":     1,
			"method": "mining.configure",
			"params": []any{
				[]string{"version-rolling"},
				map[string]any{"version-rolling.mask": "1FFFE000", "version-rolling.min-bit-count": 16},
			},
		})
		cfg := dc.readResp("1")
		cfgMap, _ := cfg.Result.(map[string]any)
		if cfgMap["version-rolling"] != true || cfgMap["version-rolling.mask"] != "1fffe000" {
			t.Fatalf("unexpected cgminer configure result: %+v", cfgMap)
		}

		dc.send(map[string]any{"id": 2, "method": "mining.subscribe", "params": []any{"cgminer/4.11.1"}})
		sub := dc.readResp("2")
		en1Hex := sub.Result.([]any)[1].(string)

		dc.send(map[string]any{"id": 3, "method": "mining.extranonce.subscribe", "params": []any{}})
		if ex := dc.readResp("3"); ex.Result != true {
			t.Fatalf("extranonce.subscribe failed: %+v", ex)
		}

		dc.send(map[string]any{"id": 4, "method": "mining.authorize", "params": []any{"antminer.s19", "x"}})
		if auth := dc.readResp("4"); auth.Result != true {
			t.Fatalf("authorize failed: %+v", auth)
		}

		jobID, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, ntimeHex := dc.waitNotifyJob()
		en2Hex := "00000001"
		nonceHex, vbHex := solveBlockFromNotify(t, en1Hex, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, 0x1fffe000, en2Hex)

		// Verify uppercase hex fields sent by certain cgminer builds are accepted cleanly.
		dc.send(map[string]any{
			"id":     5,
			"method": "mining.submit",
			"params": []any{
				"antminer.s19",
				jobID,
				strings.ToUpper(en2Hex),
				strings.ToUpper(ntimeHex),
				strings.ToUpper(nonceHex),
				strings.ToUpper(vbHex),
			},
		})
		if subResp := dc.readResp("5"); subResp.Result != true || subResp.Error != nil {
			t.Fatalf("cgminer uppercase submit failed: %+v", subResp)
		}
		if len(mock.AcceptedBlocks()) != 1 {
			t.Fatalf("expected 1 accepted block, got %d", len(mock.AcceptedBlocks()))
		}
	})

	t.Run("WhatsMiner_btminer_string_IDs_and_empty_password", func(t *testing.T) {
		mock, _, srv, _, cancel := startTestPool(t, 0x207fffff, 1e-10)
		defer cancel()

		dc := dialDialectClient(t, srv.Addr().String())
		// WhatsMiner btminer commonly uses string JSON-RPC IDs and empty password "".
		dc.send(map[string]any{
			"id":     "wm-cfg",
			"method": "mining.configure",
			"params": []any{[]string{"version-rolling"}, map[string]any{"version-rolling.mask": "1fffe000", "version-rolling.min-bit-count": 8}},
		})
		cfg := dc.readResp(`"wm-cfg"`)
		if cfg.Result.(map[string]any)["version-rolling"] != true {
			t.Fatalf("whatsminer configure failed: %+v", cfg)
		}

		dc.send(map[string]any{"id": "wm-sub", "method": "mining.subscribe", "params": []any{"btminer/2023.1"}})
		en1Hex := dc.readResp(`"wm-sub"`).Result.([]any)[1].(string)

		dc.send(map[string]any{"id": "wm-auth", "method": "mining.authorize", "params": []any{"whatsminer-m50", ""}})
		if auth := dc.readResp(`"wm-auth"`); auth.Result != true {
			t.Fatalf("whatsminer auth failed: %+v", auth)
		}

		jobID, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, ntimeHex := dc.waitNotifyJob()
		nonceHex, vbHex := solveBlockFromNotify(t, en1Hex, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, 0x1fffe000, "00000002")

		dc.send(map[string]any{
			"id":     "wm-sub1",
			"method": "mining.submit",
			"params": []any{"whatsminer-m50", jobID, "00000002", ntimeHex, nonceHex, vbHex},
		})
		if r := dc.readResp(`"wm-sub1"`); r.Result != true || r.Error != nil {
			t.Fatalf("whatsminer submit failed: %+v", r)
		}
		if len(mock.AcceptedBlocks()) != 1 {
			t.Fatalf("expected 1 accepted block, got %d", len(mock.AcceptedBlocks()))
		}
	})

	t.Run("Bitaxe_ESPMiner_subscribe_before_configure_suggest_diff_and_ping", func(t *testing.T) {
		mock, _, srv, _, cancel := startTestPool(t, 0x207fffff, 1e-10)
		defer cancel()

		dc := dialDialectClient(t, srv.Addr().String())
		// ESP-Miner / Bitaxe sends subscribe before configure, suggest_difficulty before authorize, and mining.ping.
		dc.send(map[string]any{"id": 1, "method": "mining.subscribe", "params": []any{"bitaxe/BM1370/v2.4.0"}})
		en1Hex := dc.readResp("1").Result.([]any)[1].(string)

		dc.send(map[string]any{
			"id":     2,
			"method": "mining.configure",
			"params": []any{[]string{"version-rolling"}, map[string]any{"version-rolling.mask": "1fffe000", "version-rolling.min-bit-count": 16}},
		})
		if dc.readResp("2").Result.(map[string]any)["version-rolling"] != true {
			t.Fatalf("bitaxe late configure failed")
		}

		dc.send(map[string]any{"id": 3, "method": "mining.suggest_difficulty", "params": []any{1e-11}})
		if dc.readResp("3").Result != true {
			t.Fatalf("bitaxe suggest_difficulty failed")
		}

		dc.send(map[string]any{"id": 4, "method": "mining.authorize", "params": []any{"bitaxe-gamma", "x"}})
		if dc.readResp("4").Result != true {
			t.Fatalf("bitaxe authorize failed")
		}

		dc.send(map[string]any{"id": 5, "method": "mining.ping", "params": []any{}})
		if dc.readResp("5").Result != "pong" {
			t.Fatalf("bitaxe mining.ping expected pong")
		}

		jobID, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, ntimeHex := dc.waitNotifyJob()
		nonceHex, vbHex := solveBlockFromNotify(t, en1Hex, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, 0x1fffe000, "00000003")

		dc.send(map[string]any{
			"id":     6,
			"method": "mining.submit",
			"params": []any{"bitaxe-gamma", jobID, "00000003", ntimeHex, nonceHex, vbHex},
		})
		if r := dc.readResp("6"); r.Result != true || r.Error != nil {
			t.Fatalf("bitaxe submit failed: %+v", r)
		}
		if len(mock.AcceptedBlocks()) != 1 {
			t.Fatalf("expected 1 accepted block, got %d", len(mock.AcceptedBlocks()))
		}
	})

	t.Run("Legacy_5_param_and_trailing_null_no_configure", func(t *testing.T) {
		mock, _, srv, _, cancel := startTestPool(t, 0x207fffff, 1e-10)
		defer cancel()

		dc := dialDialectClient(t, srv.Addr().String())
		dc.send(map[string]any{"id": 1, "method": "mining.subscribe", "params": []any{"NerdMinerV2/1.6"}})
		en1Hex := dc.readResp("1").Result.([]any)[1].(string)
		dc.send(map[string]any{"id": 2, "method": "mining.authorize", "params": []any{"nerdminer", "x"}})
		_ = dc.readResp("2")

		// 5-param legacy submit without version_bits
		jobID, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, ntimeHex := dc.waitNotifyJob()
		nonceHex, _ := solveBlockFromNotify(t, en1Hex, prevHex, cb1Hex, cb2Hex, branches, ver, bits, ntime, 0, "00000004")
		dc.send(map[string]any{
			"id":     3,
			"method": "mining.submit",
			"params": []any{"nerdminer", jobID, "00000004", ntimeHex, nonceHex},
		})
		if r := dc.readResp("3"); r.Result != true || r.Error != nil {
			t.Fatalf("5-param legacy submit failed: %+v", r)
		}

		// Clear old notification so we wait for the next height's fresh notify
		dc.notifs = nil
		jobID2, prevHex2, cb1Hex2, cb2Hex2, branches2, ver2, bits2, ntime2, ntimeHex2 := dc.waitNotifyJob()
		nonceHex2, _ := solveBlockFromNotify(t, en1Hex, prevHex2, cb1Hex2, cb2Hex2, branches2, ver2, bits2, ntime2, 0, "00000005")
		dc.send(map[string]any{
			"id":     4,
			"method": "mining.submit",
			"params": []any{"nerdminer", jobID2, "00000005", ntimeHex2, nonceHex2, nil},
		})
		if r := dc.readResp("4"); r.Result != true || r.Error != nil {
			t.Fatalf("6th-param-null legacy submit failed: %+v", r)
		}

		if len(mock.AcceptedBlocks()) != 2 {
			t.Fatalf("expected 2 accepted blocks, got %d", len(mock.AcceptedBlocks()))
		}
	})
}
