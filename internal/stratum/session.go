package stratum

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/bits"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

var errLineTooLong = errors.New("stratum line exceeds max length")

const (
	sessionReadTimeout  = 5 * time.Minute
	sessionWriteTimeout = 10 * time.Second
	sendQueueCapacity   = 64
)

type session struct {
	server      *Server
	conn        net.Conn
	remoteIP    netip.Addr
	remoteAddr  string
	extraNonce1 []byte
	en1Hex      string

	mu             sync.Mutex
	subscribed     bool
	authorized     bool
	worker         string
	versionRolling bool
	versionMask    uint32
	vardiff        *VarDiff
	currentDiff    float64
	graceDiff      float64
	graceUntil     time.Time

	sendCh    chan any
	closeOnce sync.Once
	closedCh  chan struct{}
}

func newSession(srv *Server, conn net.Conn, remoteIP netip.Addr, en1 []byte, initDiff float64) *session {
	return &session{
		server:      srv,
		conn:        conn,
		remoteIP:    remoteIP,
		remoteAddr:  conn.RemoteAddr().String(),
		extraNonce1: en1,
		en1Hex:      hex.EncodeToString(en1),
		worker:      "anonymous",
		vardiff: NewVarDiff(VarDiffConfig{
			InitialDiff:    initDiff,
			MinDiff:        srv.cfg.MinDiff,
			MaxDiff:        srv.cfg.MaxDiff,
			TargetInterval: 10 * time.Second,
			RetargetWindow: 6,
		}),
		currentDiff: initDiff,
		graceDiff:   initDiff,
		sendCh:      make(chan any, sendQueueCapacity),
		closedCh:    make(chan struct{}),
	}
}

func (s *session) run(ctx context.Context) {
	defer s.close()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.writeLoop(ctx)
	}()

	reader := bufio.NewReaderSize(s.conn, MaxLineBytes+1)
	for {
		if ctx.Err() != nil {
			break
		}
		_ = s.conn.SetReadDeadline(time.Now().Add(sessionReadTimeout))
		line, err := readLineBounded(reader, MaxLineBytes)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				s.server.cfg.Guard.RecordInvalid(s.remoteIP)
				s.server.cfg.Logger.Warn("closing connection due to oversized stratum line", "remote", s.remoteAddr)
			} else if !errors.Is(err, io.EOF) && ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				s.server.cfg.Logger.Debug("stratum read ended", "remote", s.remoteAddr, "err", err)
			}
			break
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		s.handleLine(ctx, []byte(trimmed))
	}

	s.close()
	wg.Wait()

	s.mu.Lock()
	wasAuth := s.authorized
	worker := s.worker
	s.mu.Unlock()
	if wasAuth {
		s.server.cfg.Sink.OnWorkerDisconnect(worker, s.remoteAddr)
	}
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		close(s.closedCh)
		_ = s.conn.Close()
	})
}

func (s *session) enqueue(msg any) {
	select {
	case <-s.closedCh:
		return
	default:
	}
	select {
	case s.sendCh <- msg:
	case <-s.closedCh:
	default:
		// Slow/unresponsive client: drop connection cleanly so broadcast never blocks.
		s.close()
	}
}

func (s *session) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closedCh:
			return
		case msg := <-s.sendCh:
			data, err := json.Marshal(msg)
			if err != nil {
				continue
			}
			data = append(data, '\n')
			_ = s.conn.SetWriteDeadline(time.Now().Add(sessionWriteTimeout))
			if _, err := s.conn.Write(data); err != nil {
				s.close()
				return
			}
		}
	}
}

func (s *session) replyResult(id json.RawMessage, res any) {
	s.enqueue(rpcResponse{ID: normalizeID(id), Result: res, Error: nil})
}

func (s *session) replyError(id json.RawMessage, code int, msg string) {
	s.enqueue(rpcResponse{ID: normalizeID(id), Result: nil, Error: stratumErr(code, msg)})
}

func (s *session) pushDifficulty(diff float64) {
	s.enqueue(rpcNotification{
		ID:     nil,
		Method: "mining.set_difficulty",
		Params: []any{diff},
	})
}

func (s *session) pushJob(job *Job, forceClean bool) {
	if job == nil {
		return
	}
	s.pushJobWithClean(job, job.CleanJobs || forceClean)
}

func (s *session) pushJobWithClean(job *Job, clean bool) {
	if job == nil {
		return
	}
	s.mu.Lock()
	ready := s.authorized && s.subscribed
	s.mu.Unlock()
	if !ready {
		return
	}
	s.enqueue(rpcNotification{
		ID:     nil,
		Method: "mining.notify",
		Params: job.NotifyParamsWithClean(clean),
	})
}

func (s *session) handleLine(ctx context.Context, raw []byte) {
	var msg rpcIncoming
	if err := json.Unmarshal(raw, &msg); err != nil {
		if s.server.cfg.Guard.RecordInvalid(s.remoteIP) {
			s.close()
		} else {
			s.replyError(nil, ErrCodeOther, "invalid JSON")
		}
		return
	}

	switch msg.Method {
	case "mining.configure":
		s.handleConfigure(msg)
	case "mining.subscribe":
		s.handleSubscribe(msg)
	case "mining.authorize":
		s.handleAuthorize(msg)
	case "mining.submit":
		s.handleSubmit(ctx, msg)
	case "mining.extranonce.subscribe":
		s.replyResult(msg.ID, true)
	case "mining.ping":
		s.replyResult(msg.ID, "pong")
	case "mining.suggest_difficulty":
		s.handleSuggestDifficulty(msg)
	default:
		s.replyError(msg.ID, ErrCodeOther, "unsupported method")
	}
}

func (s *session) handleConfigure(msg rpcIncoming) {
	res := make(map[string]any)
	if len(msg.Params) >= 1 {
		var exts []string
		_ = json.Unmarshal(msg.Params[0], &exts)
		var extParams map[string]any
		if len(msg.Params) >= 2 {
			_ = json.Unmarshal(msg.Params[1], &extParams)
		}

		for _, ext := range exts {
			if ext == "version-rolling" {
				reqMask := DefaultVersionRollingMask
				minBits := 1
				if extParams != nil {
					if rawMask, ok := extParams["version-rolling.mask"].(string); ok && rawMask != "" {
						if parsed, err := strconv.ParseUint(rawMask, 16, 32); err == nil {
							reqMask = uint32(parsed)
						}
					}
					if rawMin, ok := extParams["version-rolling.min-bit-count"].(float64); ok && rawMin > 0 {
						minBits = int(rawMin)
					}
				}
				effMask := reqMask & DefaultVersionRollingMask
				if effMask != 0 && bits.OnesCount32(effMask) >= minBits {
					s.mu.Lock()
					s.versionRolling = true
					s.versionMask = effMask
					s.mu.Unlock()
					res["version-rolling"] = true
					res["version-rolling.mask"] = fmt.Sprintf("%08x", effMask)
				} else {
					res["version-rolling"] = false
				}
			}
		}
	}
	s.replyResult(msg.ID, res)
}

func (s *session) handleSubscribe(msg rpcIncoming) {
	s.mu.Lock()
	s.subscribed = true
	alreadyAuth := s.authorized
	diff := s.currentDiff
	en1 := s.en1Hex
	s.mu.Unlock()

	subDetails := [][]string{
		{"mining.set_difficulty", en1},
		{"mining.notify", en1},
	}
	s.replyResult(msg.ID, []any{subDetails, en1, s.server.cfg.ExtraNonce2Size})
	if alreadyAuth {
		s.pushDifficulty(diff)
		if job := s.server.cfg.JobManager.Current(); job != nil {
			s.pushJob(job, true)
		}
	}
}

func (s *session) handleAuthorize(msg rpcIncoming) {
	workerName := "anonymous"
	if len(msg.Params) >= 1 {
		var rawWorker string
		if err := json.Unmarshal(msg.Params[0], &rawWorker); err == nil {
			workerName = sanitizeWorkerName(rawWorker)
		}
	}

	s.mu.Lock()
	wasAuth := s.authorized
	isSub := s.subscribed
	s.authorized = true
	s.worker = workerName
	diff := s.currentDiff
	s.mu.Unlock()

	s.replyResult(msg.ID, true)
	if !wasAuth {
		s.server.cfg.Sink.OnWorkerConnect(workerName, s.remoteAddr)
	}
	if isSub {
		s.pushDifficulty(diff)
		if job := s.server.cfg.JobManager.Current(); job != nil {
			s.pushJob(job, true)
		}
	}
}

func (s *session) handleSubmit(ctx context.Context, msg rpcIncoming) {
	if !s.server.cfg.Guard.AllowSubmit(s.remoteIP) {
		s.replyError(msg.ID, ErrCodeOther, "rate limit exceeded")
		return
	}

	now := time.Now()
	s.mu.Lock()
	sub := s.subscribed
	auth := s.authorized
	worker := s.worker
	vrEnabled := s.versionRolling
	vrMask := s.versionMask
	if s.graceDiff < s.currentDiff && !s.graceUntil.IsZero() && now.After(s.graceUntil) {
		s.graceDiff = s.currentDiff
		s.graceUntil = time.Time{}
	}
	curDiff := s.currentDiff
	graceDiff := s.graceDiff
	s.mu.Unlock()

	if !sub {
		s.replyError(msg.ID, ErrCodeNotSubscribed, "not subscribed")
		return
	}
	if !auth {
		s.replyError(msg.ID, ErrCodeUnauthorized, "unauthorized worker")
		return
	}
	if len(msg.Params) < 5 {
		s.replyError(msg.ID, ErrCodeOther, "invalid submit params count")
		s.recordInvalidStrike()
		return
	}

	var submitWorker, jobID, en2Hex, ntimeHex, nonceHex, versionBitsHex string
	if err := json.Unmarshal(msg.Params[0], &submitWorker); err != nil ||
		json.Unmarshal(msg.Params[1], &jobID) != nil ||
		json.Unmarshal(msg.Params[2], &en2Hex) != nil ||
		json.Unmarshal(msg.Params[3], &ntimeHex) != nil ||
		json.Unmarshal(msg.Params[4], &nonceHex) != nil {
		s.replyError(msg.ID, ErrCodeOther, "malformed submit parameters")
		s.recordInvalidStrike()
		return
	}
	if len(msg.Params) >= 6 {
		if err := json.Unmarshal(msg.Params[5], &versionBitsHex); err != nil {
			s.replyError(msg.ID, ErrCodeOther, "malformed version_bits parameter")
			s.recordInvalidStrike()
			return
		}
	}
	if submitWorker != "" {
		worker = sanitizeWorkerName(submitWorker)
	}

	emitRejected := func(status ShareStatus, code int, reason string, job *Job, shareDiff float64) {
		var netDiff float64
		var height int64
		if job != nil {
			netDiff = job.NetworkDiff
			height = job.Height
		}
		s.server.cfg.Sink.OnShare(ShareEvent{
			Worker:       worker,
			RemoteAddr:   s.remoteAddr,
			JobID:        jobID,
			ShareDiff:    shareDiff,
			WorkerDiff:   curDiff,
			NetworkDiff:  netDiff,
			Status:       status,
			RejectReason: reason,
			BlockHeight:  height,
			Timestamp:    time.Now(),
		})
		s.replyError(msg.ID, code, reason)
	}

	job, ok := s.server.cfg.JobManager.Get(jobID)
	if !ok || job.IsStale() {
		emitRejected(ShareStale, ErrCodeStaleJob, "job not found or stale", job, 0)
		return
	}

	en2Bytes, err := hex.DecodeString(en2Hex)
	if err != nil || len(en2Bytes) != s.server.cfg.ExtraNonce2Size {
		emitRejected(ShareRejected, ErrCodeOther, "invalid extraNonce2 length", job, 0)
		s.recordInvalidStrike()
		return
	}
	ntimeBytes, err := hex.DecodeString(ntimeHex)
	if err != nil || len(ntimeBytes) != 4 {
		emitRejected(ShareRejected, ErrCodeOther, "invalid ntime", job, 0)
		s.recordInvalidStrike()
		return
	}
	nonceBytes, err := hex.DecodeString(nonceHex)
	if err != nil || len(nonceBytes) != 4 {
		emitRejected(ShareRejected, ErrCodeOther, "invalid nonce", job, 0)
		s.recordInvalidStrike()
		return
	}

	ntimeVal := binary.BigEndian.Uint32(ntimeBytes)
	nonceVal := binary.BigEndian.Uint32(nonceBytes)

	if ntimeVal < job.MinTime || ntimeVal > job.CurTime+7200 {
		emitRejected(ShareRejected, ErrCodeOther, "ntime out of range", job, 0)
		s.recordInvalidStrike()
		return
	}

	effVersion := job.Version
	normVB := ""
	if versionBitsHex != "" {
		if !vrEnabled {
			emitRejected(ShareRejected, ErrCodeOther, "version-rolling not negotiated", job, 0)
			s.recordInvalidStrike()
			return
		}
		vbBytes, err := hex.DecodeString(versionBitsHex)
		if err != nil || len(vbBytes) != 4 {
			emitRejected(ShareRejected, ErrCodeOther, "invalid version_bits hex", job, 0)
			s.recordInvalidStrike()
			return
		}
		rolledBits := binary.BigEndian.Uint32(vbBytes)
		outsideMask := rolledBits &^ vrMask
		if outsideMask != 0 && outsideMask != (job.Version&^vrMask) {
			emitRejected(ShareRejected, ErrCodeOther, "version_bits outside negotiated BIP320 mask", job, 0)
			s.recordInvalidStrike()
			return
		}
		maskedRolled := rolledBits & vrMask
		effVersion = (job.Version &^ vrMask) | maskedRolled
		normVB = fmt.Sprintf("%08x", maskedRolled)
	}

	dedupKey := s.en1Hex + "|" + strings.ToLower(en2Hex) + "|" + strings.ToLower(ntimeHex) + "|" + strings.ToLower(nonceHex) + "|" + normVB
	if !job.MarkShareIfNew(dedupKey) {
		emitRejected(ShareDuplicate, ErrCodeDuplicateShare, "duplicate share", job, 0)
		s.recordInvalidStrike()
		return
	}

	coinbase := bch.AssembleCoinbase(job.Coinb1, s.extraNonce1, en2Bytes, job.Coinb2)
	cbHash := bch.DoubleSHA256(coinbase)
	merkleRoot := bch.ComputeMerkleRootFromBranches(cbHash, job.MerkleBranches)

	hdr := bch.BlockHeader{
		Version:    effVersion,
		PrevBlock:  job.PrevBlockInternal,
		MerkleRoot: merkleRoot,
		Timestamp:  ntimeVal,
		Bits:       job.Bits,
		Nonce:      nonceVal,
	}
	hdrHash := hdr.Hash()
	shareDiff := bch.HashToDifficulty(hdrHash)

	acceptDiff := curDiff
	if graceDiff < acceptDiff {
		acceptDiff = graceDiff
	}
	creditedDiff := acceptDiff
	shareTarget := bch.DifficultyToTarget(acceptDiff)
	if job.Target != nil && job.Target.Cmp(shareTarget) > 0 {
		// On regtest/very low network difficulty, a valid block must always pass share target check
		// and credited effective difficulty must never exceed the network difficulty.
		shareTarget = job.Target
		if job.NetworkDiff > 0 {
			creditedDiff = job.NetworkDiff
		}
	}
	if !bch.MeetsTarget(hdrHash, shareTarget) {
		emitRejected(ShareRejected, ErrCodeLowDifficulty, "share above target (low difficulty)", job, shareDiff)
		s.recordInvalidStrike()
		return
	}

	ev := ShareEvent{
		Worker:         worker,
		RemoteAddr:     s.remoteAddr,
		JobID:          job.ID,
		ShareDiff:      shareDiff,
		WorkerDiff:     creditedDiff,
		NetworkDiff:    job.NetworkDiff,
		Status:         ShareAccepted,
		BlockHeight:    job.Height,
		RewardSatoshis: job.CoinbaseValue,
		Timestamp:      time.Now(),
	}

	// Exact integer comparison against BCH consensus target.
	if bch.MeetsTarget(hdrHash, job.Target) {
		blockHashHex := bch.HashToDisplayHex(hdrHash)
		rawBlock := bch.SerializeFullBlock(hdr, coinbase, job.RawTxs)
		submitCtx, cancelSubmit := context.WithTimeout(context.Background(), 15*time.Second)
		err := s.server.cfg.NodeClient.SubmitBlock(submitCtx, hex.EncodeToString(rawBlock))
		cancelSubmit()
		if err != nil {
			s.server.cfg.Logger.Error("FOUND BLOCK BUT SUBMITBLOCK FAILED",
				slog.Int64("height", job.Height),
				slog.String("hash", blockHashHex),
				slog.Any("err", err),
			)
		} else {
			ev.IsBlock = true
			ev.BlockHash = blockHashHex
			s.server.cfg.JobManager.NotifyNewBlock()
			s.server.cfg.Logger.Info("BLOCK FOUND AND ACCEPTED",
				slog.Int64("height", job.Height),
				slog.String("hash", blockHashHex),
				slog.String("worker", worker),
			)
		}
	}

	s.replyResult(msg.ID, true)
	s.server.cfg.Sink.OnShare(ev)

	// Retarget VarDiff after replying so share latency stays minimal.
	// Cap difficulty at job.NetworkDiff so solo shares never exceed block difficulty.
	nowRetarget := time.Now()
	s.mu.Lock()
	newDiff, changed := s.vardiff.RecordShareCapped(nowRetarget, job.NetworkDiff)
	if changed {
		if newDiff > s.currentDiff {
			if s.graceUntil.IsZero() || !nowRetarget.Before(s.graceUntil) || s.currentDiff < s.graceDiff {
				s.graceDiff = s.currentDiff
			}
			s.graceUntil = nowRetarget.Add(35 * time.Second)
		} else {
			s.graceDiff = newDiff
			s.graceUntil = time.Time{}
		}
		s.currentDiff = newDiff
	}
	s.mu.Unlock()
	if changed {
		s.pushDifficulty(newDiff)
		if curJob := s.server.cfg.JobManager.Current(); curJob != nil {
			s.pushJobWithClean(curJob, false)
		}
	}
}

func (s *session) handleSuggestDifficulty(msg rpcIncoming) {
	if len(msg.Params) < 1 {
		s.replyError(msg.ID, ErrCodeOther, "missing suggested difficulty")
		return
	}
	var reqDiff float64
	if err := json.Unmarshal(msg.Params[0], &reqDiff); err != nil || math.IsNaN(reqDiff) || math.IsInf(reqDiff, 0) || reqDiff <= 0 {
		s.replyError(msg.ID, ErrCodeOther, "invalid suggested difficulty")
		return
	}

	eff := clampFloat(reqDiff, s.server.cfg.MinDiff, s.server.cfg.MaxDiff)
	if cur := s.server.cfg.JobManager.Current(); cur != nil && cur.NetworkDiff > 0 && eff > cur.NetworkDiff {
		eff = cur.NetworkDiff
	}

	s.mu.Lock()
	s.currentDiff = eff
	s.graceDiff = eff
	s.graceUntil = time.Time{}
	s.vardiff = NewVarDiff(VarDiffConfig{
		InitialDiff:    eff,
		MinDiff:        s.server.cfg.MinDiff,
		MaxDiff:        s.server.cfg.MaxDiff,
		TargetInterval: 10 * time.Second,
		RetargetWindow: 6,
	})
	s.mu.Unlock()

	s.replyResult(msg.ID, true)
	s.pushDifficulty(eff)
}

func (s *session) recordInvalidStrike() {
	if s.server.cfg.Guard.RecordInvalid(s.remoteIP) {
		s.server.cfg.Logger.Warn("banning abusive stratum IP", "ip", s.remoteIP.String())
		s.close()
	}
}

func readLineBounded(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			return nil, errLineTooLong
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

func normalizeID(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

func sanitizeWorkerName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "anonymous"
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s) && b.Len() < 64; i++ {
		c := s[i]
		if c >= 0x20 && c <= 0x7e && c != '<' && c != '>' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "anonymous"
	}
	return b.String()
}
