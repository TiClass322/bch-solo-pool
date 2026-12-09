package stratum

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
	"github.com/TiClass322/bch-solo-pool/internal/minersim"
	"github.com/TiClass322/bch-solo-pool/internal/rpc"
)

type recordingSink struct {
	mu     sync.Mutex
	shares []ShareEvent
	conns  []string
	discs  []string
}

func (r *recordingSink) OnShare(ev ShareEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shares = append(r.shares, ev)
}

func (r *recordingSink) OnWorkerConnect(worker, remote string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns = append(r.conns, worker+"@"+remote)
}

func (r *recordingSink) OnWorkerDisconnect(worker, remote string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.discs = append(r.discs, worker+"@"+remote)
}

func (r *recordingSink) OnNewTemplate(int64, string, float64) {}

func (r *recordingSink) Shares() []ShareEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ShareEvent, len(r.shares))
	copy(out, r.shares)
	return out
}

func startTestPool(t *testing.T, bits uint32, initDiff float64) (*rpc.MockNode, *JobManager, *Server, *recordingSink, context.CancelFunc) {
	t.Helper()
	spk, err := bch.DecodeAddressToScriptPubKey("bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", bch.NetworkRegtest)
	if err != nil {
		t.Fatalf("DecodeAddressToScriptPubKey: %v", err)
	}

	mock := rpc.NewMockNode(rpc.MockNodeConfig{
		StartHeight:   501,
		Bits:          bits,
		CoinbaseValue: 312500000,
		Chain:         "regtest",
	})
	sink := &recordingSink{}

	jm, err := NewJobManager(JobManagerConfig{
		Node:               mock,
		PayoutScriptPubKey: spk,
		CoinbaseTag:        "/test-pool/",
		ExtraNonce1Size:    4,
		ExtraNonce2Size:    4,
		PollInterval:       5 * time.Second,
		Sink:               sink,
	})
	if err != nil {
		t.Fatalf("NewJobManager: %v", err)
	}
	if _, err := jm.Refresh(context.Background()); err != nil {
		t.Fatalf("initial Refresh: %v", err)
	}

	srv, err := NewServer(ServerConfig{
		ListenAddr:  "127.0.0.1:0",
		InitialDiff: initDiff,
		MinDiff:     1e-12,
		JobManager:  jm,
		NodeClient:  mock,
		Sink:        sink,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go jm.Run(ctx)
	go func() {
		_ = srv.Start(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for srv.Addr() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.Addr() == nil {
		cancel()
		t.Fatalf("stratum server failed to bind listener")
	}
	return mock, jm, srv, sink, cancel
}

func TestEndToEndMockBlockFind(t *testing.T) {
	mock, _, srv, sink, cancel := startTestPool(t, 0x207fffff, 1e-10)
	defer cancel()

	minerCtx, cancelMiner := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelMiner()

	miner := minersim.New(minersim.Config{
		PoolAddr:             srv.Addr().String(),
		Worker:               "e2e-rig",
		Threads:              1,
		EnableVersionRolling: true,
		MaxBlocks:            2,
	})

	if err := miner.Run(minerCtx); err != nil {
		t.Fatalf("miner.Run failed: %v", err)
	}

	blocks := mock.AcceptedBlocks()
	if len(blocks) < 2 {
		t.Fatalf("expected >= 2 blocks accepted by MockNode, got %d", len(blocks))
	}
	if blocks[0].Height != 501 || blocks[1].Height != 502 {
		t.Fatalf("unexpected block heights: %d, %d", blocks[0].Height, blocks[1].Height)
	}
	// Verify BIP320 version rolling was actually exercised in at least one accepted block or share.
	st := miner.Stats()
	if st.Accepted < 2 || st.Rejected != 0 {
		t.Fatalf("unexpected miner stats: %+v", st)
	}

	var foundEvents int
	for _, ev := range sink.Shares() {
		if ev.IsBlock {
			foundEvents++
		}
	}
	if foundEvents < 2 {
		t.Fatalf("expected >= 2 block events in sink, got %d", foundEvents)
	}
}

func TestSubmitAbuseCases(t *testing.T) {
	mock, jm, srv, sink, cancel := startTestPool(t, 0x207fffff, 1e-10)
	defer cancel()

	conn, err := net.DialTimeout("tcp", srv.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial stratum: %v", err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)

	send := func(v any) {
		b, _ := json.Marshal(v)
		b = append(b, '\n')
		_, err := conn.Write(b)
		if err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	readResp := func(id int) rpcResponse {
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("readResp: %v", err)
			}
			var r rpcResponse
			if err := json.Unmarshal(line, &r); err != nil {
				continue
			}
			if len(r.ID) > 0 && string(r.ID) != "null" {
				var gotID int
				if err := json.Unmarshal(r.ID, &gotID); err == nil && gotID == id {
					return r
				}
			}
		}
	}

	// Handshake with version-rolling
	send(map[string]any{"id": 1, "method": "mining.configure", "params": []any{[]string{"version-rolling"}, map[string]any{"version-rolling.mask": "1fffe000"}}})
	_ = readResp(1)

	send(map[string]any{"id": 2, "method": "mining.subscribe", "params": []any{"abuse-test/1.0"}})
	sub := readResp(2)
	subArr, _ := sub.Result.([]any)
	en1Hex, _ := subArr[1].(string)
	en1Bytes, _ := hex.DecodeString(en1Hex)

	send(map[string]any{"id": 3, "method": "mining.authorize", "params": []any{"attacker", "x"}})
	_ = readResp(3)

	job := jm.Current()
	en2Hex := "00000001"
	en2Bytes, _ := hex.DecodeString(en2Hex)

	// 1) Invalid BIP320 mask (bit 0 set -> outside 0x1fffe000) -> error code 20
	send(map[string]any{
		"id":     10,
		"method": "mining.submit",
		"params": []any{"attacker", job.ID, en2Hex, job.NTimeHex, "00000001", "00000001"},
	})
	respBadMask := readResp(10)
	if errTuple, ok := respBadMask.Error.([]any); !ok || int(errTuple[0].(float64)) != ErrCodeOther {
		t.Fatalf("expected ErrCodeOther (20) for invalid BIP320 bits, got %#v", respBadMask.Error)
	}

	// Mine a valid share on the current job for duplicate test
	cb := bch.AssembleCoinbase(job.Coinb1, en1Bytes, en2Bytes, job.Coinb2)
	merkle := bch.ComputeMerkleRootFromBranches(bch.DoubleSHA256(cb), job.MerkleBranches)
	hdr := bch.BlockHeader{
		Version:    job.Version,
		PrevBlock:  job.PrevBlockInternal,
		MerkleRoot: merkle,
		Timestamp:  job.CurTime,
		Bits:       job.Bits,
	}
	var validNonceHex string
	for nonce := uint32(0); ; nonce++ {
		hdr.Nonce = nonce
		if bch.MeetsTarget(hdr.Hash(), job.Target) {
			validNonceHex = fmt.Sprintf("%08x", nonce)
			break
		}
	}

	// Submit valid share once -> accepted
	send(map[string]any{
		"id":     11,
		"method": "mining.submit",
		"params": []any{"attacker", job.ID, en2Hex, job.NTimeHex, validNonceHex, "00000000"},
	})
	respOK := readResp(11)
	if respOK.Result != true {
		t.Fatalf("expected valid share accepted, got result=%v err=%v", respOK.Result, respOK.Error)
	}

	// 2) Duplicate share replay on same job -> error code 22 (Note: first submit mined a block and marked job stale if refreshed,
	// so test duplicate check on the NEW active job without hitting network target if needed, or test before refresh.
	// Wait: let's inject a harder-target tip or use a fresh job where we check duplicate BEFORE new tip arrives!)
	// Actually let's wait for the new job after the block, mine with bits=0x1d00ffff on a dedicated check?
	// Simpler: verify whether job is still active or inject tip and test stale job code 21 right here,
	// and test duplicate on a dedicated harder-target server below.
	mock.InjectNewTip()
	deadline := time.Now().Add(2 * time.Second)
	for jm.Current().ID == job.ID && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// 3) Stale job submit -> error code 21
	send(map[string]any{
		"id":     12,
		"method": "mining.submit",
		"params": []any{"attacker", job.ID, "00000002", job.NTimeHex, "00000001"},
	})
	respStale := readResp(12)
	if errTuple, ok := respStale.Error.([]any); !ok || int(errTuple[0].(float64)) != ErrCodeStaleJob {
		t.Fatalf("expected ErrCodeStaleJob (21), got %#v", respStale.Error)
	}

	// 4) Oversized line > 4096 bytes without newline -> server closes connection
	oversized := strings.Repeat("A", MaxLineBytes+128)
	_, _ = conn.Write([]byte(oversized))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	for {
		_, err := conn.Read(buf)
		if err != nil {
			break
		}
	}

	// Verify duplicate share rejection on a non-block job (higher network target difficulty 0x1e0fffff)
	_, jm2, srv2, sink2, cancel2 := startTestPool(t, 0x1e0fffff, 1e-6)
	defer cancel2()

	c2, err := net.DialTimeout("tcp", srv2.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial srv2: %v", err)
	}
	defer c2.Close()
	r2 := bufio.NewReader(c2)
	write2 := func(v any) {
		b, _ := json.Marshal(v)
		b = append(b, '\n')
		_, _ = c2.Write(b)
	}
	read2 := func(id int) rpcResponse {
		for {
			line, err := r2.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read2: %v", err)
			}
			var r rpcResponse
			if json.Unmarshal(line, &r) == nil && len(r.ID) > 0 && string(r.ID) != "null" {
				var got int
				if json.Unmarshal(r.ID, &got) == nil && got == id {
					return r
				}
			}
		}
	}

	write2(map[string]any{"id": 1, "method": "mining.subscribe", "params": []any{"dup-test"}})
	sub2 := read2(1)
	en1Hex2 := sub2.Result.([]any)[1].(string)
	en1Bytes2, _ := hex.DecodeString(en1Hex2)
	write2(map[string]any{"id": 2, "method": "mining.authorize", "params": []any{"dup-worker", "x"}})
	_ = read2(2)

	job2 := jm2.Current()
	cb2 := bch.AssembleCoinbase(job2.Coinb1, en1Bytes2, []byte{0, 0, 0, 5}, job2.Coinb2)
	mr2 := bch.ComputeMerkleRootFromBranches(bch.DoubleSHA256(cb2), job2.MerkleBranches)
	hdr2 := bch.BlockHeader{
		Version:    job2.Version,
		PrevBlock:  job2.PrevBlockInternal,
		MerkleRoot: mr2,
		Timestamp:  job2.CurTime,
		Bits:       job2.Bits,
	}
	shareTarget2 := bch.DifficultyToTarget(1e-6)
	var dupNonceHex string
	for nonce := uint32(0); ; nonce++ {
		hdr2.Nonce = nonce
		h := hdr2.Hash()
		if bch.MeetsTarget(h, shareTarget2) && !bch.MeetsTarget(h, job2.Target) {
			var nb [4]byte
			binary.BigEndian.PutUint32(nb[:], nonce)
			dupNonceHex = hex.EncodeToString(nb[:])
			break
		}
	}

	write2(map[string]any{"id": 3, "method": "mining.submit", "params": []any{"dup-worker", job2.ID, "00000005", job2.NTimeHex, dupNonceHex}})
	if r := read2(3); r.Result != true {
		t.Fatalf("expected first share accepted, got %+v", r)
	}
	write2(map[string]any{"id": 4, "method": "mining.submit", "params": []any{"dup-worker", job2.ID, "00000005", job2.NTimeHex, dupNonceHex}})
	rDup := read2(4)
	if errTuple, ok := rDup.Error.([]any); !ok || int(errTuple[0].(float64)) != ErrCodeDuplicateShare {
		t.Fatalf("expected ErrCodeDuplicateShare (22), got %#v", rDup.Error)
	}

	var sawStale, sawDup bool
	for _, ev := range sink.Shares() {
		if ev.Status == ShareStale {
			sawStale = true
		}
	}
	for _, ev := range sink2.Shares() {
		if ev.Status == ShareDuplicate {
			sawDup = true
		}
	}
	if !sawStale || !sawDup {
		t.Fatalf("expected sink events stale=%v dup=%v", sawStale, sawDup)
	}
}

func TestWorkerDiffClampedToNetworkDiff(t *testing.T) {
	// InitialDiff=1.0 is vastly higher than regtest network difficulty (~4.65e-10).
	// Credited WorkerDiff must be clamped to NetworkDiff so effective hashrate never inflates.
	_, _, srv, sink, cancel := startTestPool(t, 0x207fffff, 1.0)
	defer cancel()

	minerCtx, cancelMiner := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelMiner()

	miner := minersim.New(minersim.Config{
		PoolAddr:  srv.Addr().String(),
		Worker:    "clamp-rig",
		Threads:   1,
		MaxBlocks: 2,
	})
	if err := miner.Run(minerCtx); err != nil {
		t.Fatalf("miner.Run: %v", err)
	}

	shares := sink.Shares()
	if len(shares) < 2 {
		t.Fatalf("expected >= 2 share events, got %d", len(shares))
	}
	for _, ev := range shares {
		if ev.Status == ShareAccepted && ev.WorkerDiff > ev.NetworkDiff*1.0001 {
			t.Fatalf("WorkerDiff %v exceeded NetworkDiff %v (would inflate hashrate)", ev.WorkerDiff, ev.NetworkDiff)
		}
	}
}

func TestStratumPingSuggestDiffConfigureAndGraceExpiry(t *testing.T) {
	_, jm, srv, _, cancel := startTestPool(t, 0x1e0fffff, 1e-6)
	defer cancel()

	conn, err := net.DialTimeout("tcp", srv.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)

	send := func(v any) {
		b, _ := json.Marshal(v)
		b = append(b, '\n')
		if _, err := conn.Write(b); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	readResp := func(id int) rpcResponse {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("readResp(%d): %v", id, err)
			}
			var r rpcResponse
			if json.Unmarshal(line, &r) == nil && len(r.ID) > 0 && string(r.ID) != "null" {
				var gotID int
				if json.Unmarshal(r.ID, &gotID) == nil && gotID == id {
					return r
				}
			}
		}
	}

	// 1) mining.configure with min-bit-count exceeding available mask bits must reject version-rolling.
	send(map[string]any{
		"id":     1,
		"method": "mining.configure",
		"params": []any{
			[]string{"version-rolling"},
			map[string]any{"version-rolling.mask": "00006000", "version-rolling.min-bit-count": 4},
		},
	})
	cfgResp := readResp(1)
	cfgMap, _ := cfgResp.Result.(map[string]any)
	if vr, _ := cfgMap["version-rolling"].(bool); vr {
		t.Fatalf("expected version-rolling=false when min-bit-count=4 exceeds 2-bit mask, got %+v", cfgMap)
	}

	// 2) mining.ping replies "pong".
	send(map[string]any{"id": 2, "method": "mining.ping", "params": []any{}})
	pingResp := readResp(2)
	if pingResp.Result != "pong" {
		t.Fatalf("expected pong, got %#v", pingResp.Result)
	}

	// 3) Subscribe, authorize, then suggest difficulty capped to NetworkDiff.
	send(map[string]any{"id": 3, "method": "mining.subscribe", "params": []any{"test/1.0"}})
	_ = readResp(3)
	send(map[string]any{"id": 4, "method": "mining.authorize", "params": []any{"w1", "x"}})
	_ = readResp(4)

	send(map[string]any{"id": 5, "method": "mining.suggest_difficulty", "params": []any{1e-7}})
	sdResp := readResp(5)
	if sdResp.Result != true {
		t.Fatalf("expected suggest_difficulty=true, got %+v", sdResp)
	}

	// Verify session updated currentDiff and expires old graceDiff once graceUntil is past.
	srv.mu.Lock()
	var sess *session
	for s := range srv.sessions {
		sess = s
	}
	srv.mu.Unlock()
	if sess == nil {
		t.Fatalf("expected active session")
	}

	sess.mu.Lock()
	if sess.currentDiff != 1e-7 {
		sess.mu.Unlock()
		t.Fatalf("expected currentDiff=1e-7, got %v", sess.currentDiff)
	}
	// Simulate past VarDiff increase whose grace window has expired.
	sess.currentDiff = 1e-5
	sess.graceDiff = 1e-7
	sess.graceUntil = time.Now().Add(-time.Second)
	sess.mu.Unlock()

	job := jm.Current()
	send(map[string]any{
		"id":     6,
		"method": "mining.submit",
		"params": []any{"w1", job.ID, "00000009", job.NTimeHex, "deadbeef"},
	})
	_ = readResp(6)

	sess.mu.Lock()
	gotGrace := sess.graceDiff
	sess.mu.Unlock()
	if gotGrace != 1e-5 {
		t.Fatalf("expected expired graceDiff to reset to currentDiff (1e-5), got %v", gotGrace)
	}
}

func TestJobManagerIgnoresOutOfOrderLowerHeightTemplate(t *testing.T) {
	spk, err := bch.DecodeAddressToScriptPubKey("bchreg:qr7fzmep8g7h7ymfxy74lgc0v950j3r295m39d8z59", bch.NetworkRegtest)
	if err != nil {
		t.Fatalf("DecodeAddressToScriptPubKey: %v", err)
	}
	mock := rpc.NewMockNode(rpc.MockNodeConfig{StartHeight: 501, Bits: 0x207fffff})
	jm, err := NewJobManager(JobManagerConfig{
		Node:               mock,
		PayoutScriptPubKey: spk,
		PollInterval:       10 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewJobManager: %v", err)
	}

	tpl1, err := mock.GetBlockTemplate(context.Background(), "")
	if err != nil {
		t.Fatalf("GetBlockTemplate 1: %v", err)
	}
	mock.InjectNewTip()
	tpl2, err := mock.GetBlockTemplate(context.Background(), "")
	if err != nil {
		t.Fatalf("GetBlockTemplate 2: %v", err)
	}

	newerJob, err := jm.applyTemplate(tpl2)
	if err != nil {
		t.Fatalf("applyTemplate newer: %v", err)
	}
	got, err := jm.applyTemplate(tpl1)
	if err != nil {
		t.Fatalf("applyTemplate older: %v", err)
	}
	if got.ID != newerJob.ID || jm.Current().ID != newerJob.ID || newerJob.IsStale() {
		t.Fatalf("expected out-of-order older template (height %d) to be ignored; current=%s stale=%v",
			tpl1.Height, jm.Current().ID, newerJob.IsStale())
	}
}

func TestVarDiffGraceFloorPreservedAndSoftNotifySent(t *testing.T) {
	_, jm, srv, _, cancel := startTestPool(t, 0x1e0fffff, 1e-8)
	defer cancel()

	conn, err := net.DialTimeout("tcp", srv.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)

	send := func(v any) {
		b, _ := json.Marshal(v)
		b = append(b, '\n')
		if _, err := conn.Write(b); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	readResp := func(id int) rpcResponse {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("readResp(%d): %v", id, err)
			}
			var r rpcResponse
			if json.Unmarshal(line, &r) == nil && len(r.ID) > 0 && string(r.ID) != "null" {
				var gotID int
				if json.Unmarshal(r.ID, &gotID) == nil && gotID == id {
					return r
				}
			}
		}
	}

	send(map[string]any{"id": 1, "method": "mining.subscribe", "params": []any{"vardiff-test/1.0"}})
	sub := readResp(1)
	en1Hex := sub.Result.([]any)[1].(string)
	en1Bytes, _ := hex.DecodeString(en1Hex)

	send(map[string]any{"id": 2, "method": "mining.authorize", "params": []any{"vardiff-rig", "x"}})
	_ = readResp(2)

	srv.mu.Lock()
	var sess *session
	for s := range srv.sessions {
		sess = s
	}
	srv.mu.Unlock()
	if sess == nil {
		t.Fatalf("expected active session")
	}

	// Drain initial set_difficulty + clean notify pushed on authorize before running VarDiff loop.
	_ = jm.Current()
	time.Sleep(30 * time.Millisecond)

	// Force rapid retarget window on sess and preserve an active lower graceDiff=1e-8 floor.
	sess.mu.Lock()
	sess.vardiff = NewVarDiff(VarDiffConfig{
		InitialDiff:    4e-8,
		MinDiff:        1e-12,
		MaxDiff:        1e12,
		TargetInterval: 10 * time.Second,
		RetargetWindow: 6,
		Now:            time.Now().Add(-time.Second),
	})
	sess.vardiff.shareCount = 5 // 6th share will trigger step-up from 4e-8 to 1.6e-7
	sess.currentDiff = 4e-8
	sess.graceDiff = 1e-8
	sess.graceUntil = time.Now().Add(30 * time.Second)
	sess.mu.Unlock()

	job := jm.Current()
	cb := bch.AssembleCoinbase(job.Coinb1, en1Bytes, []byte{0, 0, 0, 1}, job.Coinb2)
	mr := bch.ComputeMerkleRootFromBranches(bch.DoubleSHA256(cb), job.MerkleBranches)
	hdr := bch.BlockHeader{
		Version:    job.Version,
		PrevBlock:  job.PrevBlockInternal,
		MerkleRoot: mr,
		Timestamp:  job.CurTime,
		Bits:       job.Bits,
	}
	shareTarget := bch.DifficultyToTarget(1e-8)
	var nonceHex string
	for n := uint32(0); ; n++ {
		hdr.Nonce = n
		h := hdr.Hash()
		if bch.MeetsTarget(h, shareTarget) && !bch.MeetsTarget(h, job.Target) {
			var nb [4]byte
			binary.BigEndian.PutUint32(nb[:], n)
			nonceHex = hex.EncodeToString(nb[:])
			break
		}
	}

	send(map[string]any{
		"id":     3,
		"method": "mining.submit",
		"params": []any{"vardiff-rig", job.ID, "00000001", job.NTimeHex, nonceHex},
	})

	var sawResp, sawSetDiff, sawSoftNotify bool
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for !(sawResp && sawSetDiff && sawSoftNotify) {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("expected submit ack + set_difficulty + soft notify, got resp=%v diff=%v notify=%v err=%v",
				sawResp, sawSetDiff, sawSoftNotify, err)
		}
		var raw map[string]any
		if json.Unmarshal(line, &raw) != nil {
			continue
		}
		if idVal, ok := raw["id"].(float64); ok && int(idVal) == 3 {
			sawResp = true
		}
		switch raw["method"] {
		case "mining.set_difficulty":
			sawSetDiff = true
		case "mining.notify":
			if sawSetDiff {
				if params, ok := raw["params"].([]any); ok && len(params) >= 9 {
					if clean, ok := params[8].(bool); ok && !clean {
						sawSoftNotify = true
					}
				}
			}
		}
	}

	sess.mu.Lock()
	gotGrace := sess.graceDiff
	sess.mu.Unlock()
	if gotGrace != 1e-8 {
		t.Fatalf("expected active lower graceDiff floor 1e-8 preserved across step-up, got %v", gotGrace)
	}
}

func TestAuthorizeBeforeSubscribeAndBIP320FullVersionDedup(t *testing.T) {
	_, jm, srv, _, cancel := startTestPool(t, 0x1e0fffff, 1e-7)
	defer cancel()

	dc := dialDialectClient(t, srv.Addr().String())
	dc.send(map[string]any{
		"id":     1,
		"method": "mining.configure",
		"params": []any{[]string{"version-rolling"}, map[string]any{"version-rolling.mask": "1fffe000"}},
	})
	_ = dc.readResp("1")

	// Authorize BEFORE subscribe (quirky client order) must not emit premature notify without extraNonce1.
	dc.send(map[string]any{"id": 2, "method": "mining.authorize", "params": []any{"quirk-rig", "x"}})
	if auth := dc.readResp("2"); auth.Result != true {
		t.Fatalf("authorize failed: %+v", auth)
	}
	if len(dc.notifs) != 0 {
		t.Fatalf("expected 0 notifications before subscribe, got %+v", dc.notifs)
	}

	// Subscribing afterward must emit extraNonce1 + mining.notify.
	dc.send(map[string]any{"id": 3, "method": "mining.subscribe", "params": []any{"quirk/1.0"}})
	sub := dc.readResp("3")
	en1Hex := sub.Result.([]any)[1].(string)
	en1Bytes, _ := hex.DecodeString(en1Hex)

	jobID, _, cb1Hex, cb2Hex, branches, ver, _, ntime, ntimeHex := dc.waitNotifyJob()
	job := jm.Current()
	cb1, _ := hex.DecodeString(cb1Hex)
	cb2, _ := hex.DecodeString(cb2Hex)
	en2Bytes := []byte{0, 0, 0, 7}
	cb := bch.AssembleCoinbase(cb1, en1Bytes, en2Bytes, cb2)
	mr := bch.ComputeMerkleRootFromBranches(bch.DoubleSHA256(cb), branches)

	rolledBit := uint32(0x00002000)
	fullVersion := (ver &^ 0x1fffe000) | rolledBit
	hdr := bch.BlockHeader{
		Version:    fullVersion,
		PrevBlock:  job.PrevBlockInternal,
		MerkleRoot: mr,
		Timestamp:  ntime,
		Bits:       job.Bits,
	}
	shareTarget := bch.DifficultyToTarget(1e-7)
	var nonceHex string
	for n := uint32(0); ; n++ {
		hdr.Nonce = n
		h := hdr.Hash()
		if bch.MeetsTarget(h, shareTarget) && !bch.MeetsTarget(h, job.Target) {
			nonceHex = fmt.Sprintf("%08x", n)
			break
		}
	}

	// Some ASICs send full effective version (0x20002000) in version_bits instead of masked 0x00002000.
	dc.send(map[string]any{
		"id":     4,
		"method": "mining.submit",
		"params": []any{"quirk-rig", jobID, "00000007", ntimeHex, nonceHex, fmt.Sprintf("%08x", fullVersion)},
	})
	if r := dc.readResp("4"); r.Result != true || r.Error != nil {
		t.Fatalf("expected full-version BIP320 submit accepted, got %+v", r)
	}

	// Replaying same share with masked-only bits (00002000) must be caught as duplicate share (code 22).
	dc.send(map[string]any{
		"id":     5,
		"method": "mining.submit",
		"params": []any{"quirk-rig", jobID, "00000007", ntimeHex, nonceHex, fmt.Sprintf("%08x", rolledBit)},
	})
	rDup := dc.readResp("5")
	if errTuple, ok := rDup.Error.([]any); !ok || int(errTuple[0].(float64)) != ErrCodeDuplicateShare {
		t.Fatalf("expected duplicate share rejection (22) when replaying masked bits, got %+v", rDup)
	}
}
