package loadgen

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TiClass322/bch-solo-pool/internal/bch"
)

// Config configures a concurrent Stratum v1 load benchmark run.
type Config struct {
	Target         string
	Workers        int
	Duration       time.Duration
	RatePerWorker  float64
	InvalidRatio   float64
	VersionRolling bool
	RampUp         time.Duration
	DialTimeout    time.Duration
}

// Report holds throughput, outcome counters, and RTT latency percentiles.
type Report struct {
	WorkersRequested int           `json:"workers_requested"`
	WorkersConnected int64         `json:"workers_connected"`
	ConnectErrors    int64         `json:"connect_errors"`
	Elapsed          time.Duration `json:"elapsed"`
	SubmitsSent      int64         `json:"submits_sent"`
	Accepted         int64         `json:"accepted"`
	Rejected         int64         `json:"rejected"`
	Stale            int64         `json:"stale"`
	Duplicate        int64         `json:"duplicate"`
	Errors           int64         `json:"errors"`
	ThroughputSPS    float64       `json:"throughput_sps"`
	P50              time.Duration `json:"p50"`
	P95              time.Duration `json:"p95"`
	P99              time.Duration `json:"p99"`
	Max              time.Duration `json:"max"`
}

// FormatMarkdown renders the benchmark report as a Markdown table suitable for READMEs and articles.
func (r *Report) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("| Metric | Value |\n")
	b.WriteString("|---|---|\n")
	fmt.Fprintf(&b, "| Workers Connected | %d / %d (connect errors: %d) |\n", r.WorkersConnected, r.WorkersRequested, r.ConnectErrors)
	fmt.Fprintf(&b, "| Duration | %s |\n", r.Elapsed.Round(time.Millisecond))
	fmt.Fprintf(&b, "| Submits Sent | %d |\n", r.SubmitsSent)
	fmt.Fprintf(&b, "| Throughput | %.2f shares/sec |\n", r.ThroughputSPS)
	fmt.Fprintf(&b, "| Accepted / Rejected / Stale / Dup | %d / %d / %d / %d |\n", r.Accepted, r.Rejected, r.Stale, r.Duplicate)
	fmt.Fprintf(&b, "| Transport / Timeout Errors | %d |\n", r.Errors)
	fmt.Fprintf(&b, "| Latency p50 / p95 / p99 / max | %s / %s / %s / %s |\n",
		r.P50.Round(time.Microsecond),
		r.P95.Round(time.Microsecond),
		r.P99.Round(time.Microsecond),
		r.Max.Round(time.Microsecond),
	)
	return b.String()
}

// ComputePercentiles returns nearest-rank p50, p95, p99, and max durations without mutating samples.
func ComputePercentiles(samples []time.Duration) (p50, p95, p99, max time.Duration) {
	if len(samples) == 0 {
		return 0, 0, 0, 0
	}
	sorted := make([]time.Duration, len(samples))
	copy(sorted, samples)
	slices.Sort(sorted)

	pick := func(pct float64) time.Duration {
		idx := int(math.Ceil(pct*float64(len(sorted)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return sorted[idx]
	}

	return pick(0.50), pick(0.95), pick(0.99), sorted[len(sorted)-1]
}

type wireMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type parsedJob struct {
	id           string
	prevInternal [32]byte
	coinb1       []byte
	coinb2       []byte
	branches     [][32]byte
	version      uint32
	bits         uint32
	ntime        uint32
	ntimeHex     string
}

// Run executes the concurrent Stratum v1 load benchmark and returns an aggregated Report.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	if cfg.Target == "" {
		cfg.Target = "127.0.0.1:3333"
	}
	if cfg.Workers <= 0 {
		return nil, errors.New("workers must be >= 1")
	}
	if cfg.Duration <= 0 {
		cfg.Duration = 10 * time.Second
	}
	if cfg.RatePerWorker <= 0 {
		cfg.RatePerWorker = 1.0
	}
	if cfg.InvalidRatio < 0 {
		cfg.InvalidRatio = 0
	}
	if cfg.InvalidRatio > 1 {
		cfg.InvalidRatio = 1
	}
	if cfg.RampUp < 0 {
		cfg.RampUp = 0
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 5 * time.Second
	}

	runCtx, cancel := context.WithTimeout(ctx, cfg.Duration+cfg.RampUp)
	defer cancel()

	var (
		connected atomic.Int64
		connErrs  atomic.Int64
		sent      atomic.Int64
		accepted  atomic.Int64
		rejected  atomic.Int64
		stale     atomic.Int64
		dup       atomic.Int64
		ioErrs    atomic.Int64
	)

	perWorkerLatencies := make([][]time.Duration, cfg.Workers)
	start := time.Now()

	var wg sync.WaitGroup
	for i := 0; i < cfg.Workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()

			if cfg.RampUp > 0 && cfg.Workers > 1 {
				delay := time.Duration(int64(cfg.RampUp) * int64(workerID) / int64(cfg.Workers))
				select {
				case <-runCtx.Done():
					return
				case <-time.After(delay):
				}
			}

			lats := runVirtualWorker(runCtx, cfg, workerID,
				&connected, &connErrs, &sent, &accepted, &rejected, &stale, &dup, &ioErrs)
			perWorkerLatencies[workerID] = lats
		}(i)
	}

	wg.Wait()
	elapsed := time.Since(start)
	if elapsed <= 0 {
		elapsed = time.Millisecond
	}

	totalSamples := 0
	for _, s := range perWorkerLatencies {
		totalSamples += len(s)
	}
	merged := make([]time.Duration, 0, totalSamples)
	for _, s := range perWorkerLatencies {
		merged = append(merged, s...)
	}

	p50, p95, p99, maxLat := ComputePercentiles(merged)
	totalSent := sent.Load()

	return &Report{
		WorkersRequested: cfg.Workers,
		WorkersConnected: connected.Load(),
		ConnectErrors:    connErrs.Load(),
		Elapsed:          elapsed,
		SubmitsSent:      totalSent,
		Accepted:         accepted.Load(),
		Rejected:         rejected.Load(),
		Stale:            stale.Load(),
		Duplicate:        dup.Load(),
		Errors:           ioErrs.Load(),
		ThroughputSPS:    float64(totalSent) / elapsed.Seconds(),
		P50:              p50,
		P95:              p95,
		P99:              p99,
		Max:              maxLat,
	}, nil
}

func runVirtualWorker(
	ctx context.Context,
	cfg Config,
	workerID int,
	connected, connErrs, sent, accepted, rejected, stale, dup, ioErrs *atomic.Int64,
) []time.Duration {
	dialer := net.Dialer{Timeout: cfg.DialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", cfg.Target)
	if err != nil {
		connErrs.Add(1)
		return nil
	}
	defer conn.Close()

	stopCloser := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopCloser()

	reader := bufio.NewReader(conn)
	workerName := fmt.Sprintf("loadgen-%04d", workerID)

	var nextID uint64
	sendMsg := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err = conn.Write(b)
		return err
	}

	var (
		vrEnabled   bool
		vrMask      uint32
		en1         []byte
		en2Size     int
		shareTarget = bch.DifficultyToTarget(1.0)
		curJob      *parsedJob
	)

	handleNotif := func(msg wireMsg) {
		switch msg.Method {
		case "mining.set_difficulty":
			var params []float64
			if json.Unmarshal(msg.Params, &params) == nil && len(params) >= 1 && params[0] > 0 {
				shareTarget = bch.DifficultyToTarget(params[0])
			}
		case "mining.notify":
			if j, err := parseJobNotify(msg.Params); err == nil {
				curJob = j
			}
		}
	}

	readResp := func(targetID uint64) (wireMsg, error) {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return wireMsg{}, err
			}
			var msg wireMsg
			if err := json.Unmarshal(line, &msg); err != nil {
				continue
			}
			if msg.Method != "" {
				handleNotif(msg)
				continue
			}
			var id uint64
			if json.Unmarshal(msg.ID, &id) == nil && id == targetID {
				return msg, nil
			}
		}
	}

	if cfg.VersionRolling {
		nextID++
		if err := sendMsg(map[string]any{
			"id":     nextID,
			"method": "mining.configure",
			"params": []any{
				[]string{"version-rolling"},
				map[string]any{"version-rolling.mask": "1fffe000"},
			},
		}); err != nil {
			connErrs.Add(1)
			return nil
		}
		resp, err := readResp(nextID)
		if err != nil {
			connErrs.Add(1)
			return nil
		}
		var res map[string]any
		if json.Unmarshal(resp.Result, &res) == nil {
			if ok, _ := res["version-rolling"].(bool); ok {
				if ms, _ := res["version-rolling.mask"].(string); ms != "" {
					if v, err := strconv.ParseUint(ms, 16, 32); err == nil {
						vrEnabled = true
						vrMask = uint32(v)
					}
				}
			}
		}
	}

	nextID++
	if err := sendMsg(map[string]any{
		"id":     nextID,
		"method": "mining.subscribe",
		"params": []any{"bch-loadgen/1.0"},
	}); err != nil {
		connErrs.Add(1)
		return nil
	}
	subResp, err := readResp(nextID)
	if err != nil {
		connErrs.Add(1)
		return nil
	}
	var subTuple []json.RawMessage
	if json.Unmarshal(subResp.Result, &subTuple) != nil || len(subTuple) < 3 {
		connErrs.Add(1)
		return nil
	}
	var en1Hex string
	if json.Unmarshal(subTuple[1], &en1Hex) != nil {
		connErrs.Add(1)
		return nil
	}
	en1, err = hex.DecodeString(en1Hex)
	if err != nil {
		connErrs.Add(1)
		return nil
	}
	if json.Unmarshal(subTuple[2], &en2Size) != nil || en2Size <= 0 {
		connErrs.Add(1)
		return nil
	}

	nextID++
	if err := sendMsg(map[string]any{
		"id":     nextID,
		"method": "mining.authorize",
		"params": []any{workerName, "x"},
	}); err != nil {
		connErrs.Add(1)
		return nil
	}
	authResp, err := readResp(nextID)
	if err != nil {
		connErrs.Add(1)
		return nil
	}
	var authOK bool
	if json.Unmarshal(authResp.Result, &authOK) != nil || !authOK {
		connErrs.Add(1)
		return nil
	}

	// Wait briefly until initial mining.notify delivers a job.
	for curJob == nil {
		if ctx.Err() != nil {
			connErrs.Add(1)
			return nil
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := reader.ReadBytes('\n')
		if err != nil {
			connErrs.Add(1)
			return nil
		}
		var msg wireMsg
		if json.Unmarshal(line, &msg) == nil && msg.Method != "" {
			handleNotif(msg)
		}
	}

	connected.Add(1)

	interval := time.Duration(float64(time.Second) / cfg.RatePerWorker)
	if interval < 5*time.Millisecond {
		interval = 5 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var latencies []time.Duration
	var submitSeq uint64
	en2 := make([]byte, en2Size)

	for {
		select {
		case <-ctx.Done():
			return latencies
		case <-ticker.C:
		}

		submitSeq++
		if en2Size >= 4 {
			binary.BigEndian.PutUint32(en2[en2Size-4:], uint32(submitSeq))
		} else {
			en2[en2Size-1] = byte(submitSeq)
		}
		en2Hex := hex.EncodeToString(en2)

		// Deterministic invalid-ratio selection per worker.
		sendInvalid := cfg.InvalidRatio > 0 && float64((submitSeq+uint64(workerID))%1000)/1000.0 < cfg.InvalidRatio

		var nonceHex string
		var params []any
		if sendInvalid {
			// Invalid BIP320 bit (0x00000001 outside 0x1fffe000) or short nonce when VR disabled.
			if vrEnabled {
				params = []any{workerName, curJob.id, en2Hex, curJob.ntimeHex, "00000001", "00000001"}
			} else {
				params = []any{workerName, curJob.id, en2Hex, curJob.ntimeHex, "bad"}
			}
		} else {
			nonceHex = solveShareNonce(curJob, en1, en2, shareTarget, vrEnabled, vrMask, 32768)
			params = []any{workerName, curJob.id, en2Hex, curJob.ntimeHex, nonceHex}
			if vrEnabled {
				params = append(params, "00000000")
			}
		}

		nextID++
		tStart := time.Now()
		if err := sendMsg(map[string]any{
			"id":     nextID,
			"method": "mining.submit",
			"params": params,
		}); err != nil {
			if ctx.Err() != nil {
				return latencies
			}
			ioErrs.Add(1)
			return latencies
		}
		sent.Add(1)

		resp, err := readResp(nextID)
		lat := time.Since(tStart)
		if err != nil {
			if ctx.Err() != nil {
				return latencies
			}
			ioErrs.Add(1)
			return latencies
		}
		latencies = append(latencies, lat)

		if len(resp.Error) > 0 && string(resp.Error) != "null" {
			var errTuple []any
			if json.Unmarshal(resp.Error, &errTuple) == nil && len(errTuple) >= 1 {
				if code, ok := errTuple[0].(float64); ok {
					switch int(code) {
					case 21:
						stale.Add(1)
					case 22:
						dup.Add(1)
					default:
						rejected.Add(1)
					}
					continue
				}
			}
			rejected.Add(1)
		} else if string(resp.Result) == "true" {
			accepted.Add(1)
		} else {
			rejected.Add(1)
		}
	}
}

func solveShareNonce(job *parsedJob, en1, en2 []byte, target *big.Int, vrEnabled bool, vrMask uint32, maxAttempts uint32) string {
	cb := bch.AssembleCoinbase(job.coinb1, en1, en2, job.coinb2)
	cbHash := bch.DoubleSHA256(cb)
	mr := bch.ComputeMerkleRootFromBranches(cbHash, job.branches)

	effVer := job.version
	if vrEnabled && vrMask != 0 {
		effVer = job.version &^ vrMask
	}
	hdr := bch.BlockHeader{
		Version:    effVer,
		PrevBlock:  job.prevInternal,
		MerkleRoot: mr,
		Timestamp:  job.ntime,
		Bits:       job.bits,
	}
	for n := uint32(0); n < maxAttempts; n++ {
		hdr.Nonce = n
		if bch.MeetsTarget(hdr.Hash(), target) {
			return fmt.Sprintf("%08x", n)
		}
	}
	return "00000000"
}

func parseJobNotify(raw json.RawMessage) (*parsedJob, error) {
	var params []json.RawMessage
	if err := json.Unmarshal(raw, &params); err != nil || len(params) < 9 {
		return nil, errors.New("invalid notify params")
	}
	var jobID, prevHex, cb1Hex, cb2Hex, verHex, nbitsHex, ntimeHex string
	var branchHexes []string
	if err := json.Unmarshal(params[0], &jobID); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(params[1], &prevHex)
	_ = json.Unmarshal(params[2], &cb1Hex)
	_ = json.Unmarshal(params[3], &cb2Hex)
	_ = json.Unmarshal(params[4], &branchHexes)
	_ = json.Unmarshal(params[5], &verHex)
	_ = json.Unmarshal(params[6], &nbitsHex)
	_ = json.Unmarshal(params[7], &ntimeHex)

	prevInternal, err := bch.ParseStratumPrevHash(prevHex)
	if err != nil {
		return nil, err
	}
	cb1, err := hex.DecodeString(cb1Hex)
	if err != nil {
		return nil, err
	}
	cb2, err := hex.DecodeString(cb2Hex)
	if err != nil {
		return nil, err
	}
	branches := make([][32]byte, len(branchHexes))
	for i, bh := range branchHexes {
		b, err := hex.DecodeString(bh)
		if err != nil || len(b) != 32 {
			return nil, errors.New("invalid merkle branch")
		}
		copy(branches[i][:], b)
	}
	verBytes, err := hex.DecodeString(verHex)
	if err != nil || len(verBytes) != 4 {
		return nil, errors.New("invalid version hex")
	}
	bitsBytes, err := hex.DecodeString(nbitsHex)
	if err != nil || len(bitsBytes) != 4 {
		return nil, errors.New("invalid nbits hex")
	}
	ntimeBytes, err := hex.DecodeString(ntimeHex)
	if err != nil || len(ntimeBytes) != 4 {
		return nil, errors.New("invalid ntime hex")
	}

	return &parsedJob{
		id:           jobID,
		prevInternal: prevInternal,
		coinb1:       cb1,
		coinb2:       cb2,
		branches:     branches,
		version:      binary.BigEndian.Uint32(verBytes),
		bits:         binary.BigEndian.Uint32(bitsBytes),
		ntime:        binary.BigEndian.Uint32(ntimeBytes),
		ntimeHex:     ntimeHex,
	}, nil
}
