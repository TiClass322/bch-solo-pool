---
description: Architectural, BCH consensus, telemetry, and security invariants for bch-solo-pool.
---

# bch-solo-pool Project Rules

## BCH Consensus Invariants (Fail Closed)
- **Strictly Non-SegWit:** `getblocktemplate` MUST pass `"rules": []` (never `"segwit"`). Coinbase transactions MUST NOT include SegWit marker/flag/witness commitments.
- **BIP34 Minimal Height Encoding:** Heights `1..16` MUST encode as direct opcodes `OP_1..OP_16` (`0x51..0x60`), never `01 <h>`. Positive heights whose MSB has bit `0x80` set require a trailing `0x00` sign byte.
- **BCH Minimum Transaction Size & CTOR:** Assembled coinbase transactions must be `>= 65` bytes (`bch.MinBCHTxSize`) with `scriptSig` strictly in `[2..100]` bytes. Preserve BCHN's canonical transaction order (CTOR) in Merkle branches and `SerializeFullBlock`.
- **Exact Target Check:** Winning blocks MUST be detected via exact 256-bit `*big.Int` comparison (`bch.MeetsTarget`), never `float64` difficulty comparison.

## Pool Accounting & Telemetry Invariants
- **Effective Hashrate & VarDiff Cap:** Compute effective hashrate from credited `WorkerDiff` (never lucky `ShareDiff`). Both `VarDiff` (`RecordShareCapped`) and credited `WorkerDiff` MUST be capped at `<= job.NetworkDiff` so low-difficulty/regtest sessions never inflate reported hashrate.
- **RPC Latency Histogram:** `bchpool_gbt_latency_seconds` MUST observe only non-blocking `GetBlockTemplate` calls (`longPollID == ""`), never blocking long-poll waits.
- **Synchronous Port Binding:** Always call `net.Listen` synchronously and confirm bind success BEFORE logging `"listening"` for HTTP/metrics/pprof listeners.

## Pure-Go, Persistence & Security
- **Zero CGO (`CGO_ENABLED=0`):** Keep all dependencies pure-Go so `windows/amd64`, `linux/amd64`, and `linux/arm64` static builds succeed without C toolchains.
- **SQLite Concurrency:** Always use `modernc.org/sqlite` with WAL mode (`filepath.ToSlash` in URI DSN) and `db.SetMaxOpenConns(1)`. All SQL queries MUST be parameterized.
- **Web Dashboard & Secrets:** Never use `innerHTML` or inline `<script>`/`<style>` in `internal/web/static/` (strict CSP `default-src 'self'`). Never expose `pprof` on `http.DefaultServeMux`. Never log `RPCPass` or `TelegramBotToken` (strip URLs from `*url.Error`).
- **Linux Scripts on Windows:** Keep `scripts/*.sh` strictly LF (`\n`, UTF-8 without BOM) so GitHub Actions Linux runners never fail on `\r`.
