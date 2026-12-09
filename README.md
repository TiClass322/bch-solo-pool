# bch-solo-pool

[![CI](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml/badge.svg)](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](https://go.dev/)
[![CGO](https://img.shields.io/badge/CGO-0%20(Pure--Go)-0ac18e)](#architecture)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A lightweight, pure-Go (`CGO_ENABLED=0`), single-binary **Bitcoin Cash (BCH) Solo Mining Pool** (Stratum v1) built to talk directly to your own pruned Bitcoin Cash Node (`-prune=550`, ~10 GB on disk instead of 200+ GB) with **0% pool fees**.

Includes an embedded live SSE dashboard (`go:embed`), Poisson solo lottery calculator, pure-Go SQLite (WAL) persistence, per-IP anti-flood guard, Prometheus `/metrics`, optional Telegram alerts, a CPU Stratum miner simulator, a concurrent Stratum load benchmark (`cmd/loadgen`), and automated real-BCHN `regtest` CI verification.

---

## Architecture

```mermaid
flowchart LR
    subgraph Miners["Miners (Stratum v1 / TCP :3333)"]
        ASIC["WhatsMiner / Bitaxe"]
        SIM["cmd/miner-sim (CPU Emulator)"]
        LOAD["cmd/loadgen (Benchmark)"]
    end

    subgraph Pool["bch-solo-pool (Single Pure-Go Binary, CGO_ENABLED=0)"]
        GUARD["Anti-Flood Guard (CIDR, IP Cap, Token Bucket, 4KB Line Cap, Ban)"]
        STRATUM["Stratum v1 Server (BIP320 AsicBoost, VarDiff, Dedup)"]
        JOBS["Job Manager + BCH Builder (CashAddr, BIP34, CTOR)"]
        STORE["Sliding RingBuffer + SQLite (WAL)"]
        WEB["Embedded Live UI (go:embed) + SSE (/api/events)"]
        PROM["Prometheus (/metrics)"]
        TG["Telegram Alerts (Block / Best Share)"]
    end

    subgraph Node["Block Template Source"]
        BCHN["BCHN Node (Pruned / Regtest) JSON-RPC + ZMQ hashblock"]
        MOCK["Built-in Cryptographic MockNode (--demo)"]
    end

    ASIC --> GUARD
    SIM --> GUARD
    LOAD --> GUARD
    GUARD --> STRATUM
    STRATUM <--> JOBS
    JOBS <-->|"getblocktemplate + submitblock + ZMQ"| BCHN
    JOBS <-->|"Mock GBT + Block Validator"| MOCK
    STRATUM --> STORE
    JOBS --> STORE
    STORE --> WEB
    STORE --> PROM
    STORE --> TG
```

### BCH-Native Design Choices
- **Strictly Non-SegWit:** Bitcoin Cash does not use Segregated Witness. `getblocktemplate` sends `rules: []` (never `"segwit"`), coinbase transactions contain zero witness commitments, canonical transaction ordering (CTOR) is preserved in Merkle branches, and coinbase byte length is padded to satisfy BCH's 65-byte minimum transaction size (`May 2023` rule).
- **Exact Consensus Primitives:** Full CashAddr (`bitcoincash:`, `bchtest:`, `bchreg:`, P2PKH-20, P2SH-20, P2SH-32) Polymod & Legacy Base58Check decoding, BIP34 minimal CScript height encoding (`OP_1..OP_16` for heights `1..16` + sign-bit padding), Stratum `prevhash` 4-byte word swapping, and exact 256-bit `*big.Int` block target verification.
- **BIP320 AsicBoost (`version-rolling`):** Negotiates `0x1fffe000` via `mining.configure` and validates incoming `version_bits` strictly inside the negotiated mask for both share verification and full block assembly.
- **Pure-Go Everywhere (`CGO_ENABLED=0`):** Zero C toolchains required — builds statically for `linux/amd64`, `linux/arm64` (Raspberry Pi / Umbrel), and `windows/amd64` using pure-Go `go-zeromq/zmq4`, `modernc.org/sqlite`, and `prometheus/client_golang`.

---

## Measured Performance & Resource Footprint

Measured on Windows 11 (`go1.27.0`, 100 concurrent virtual Stratum miners, SQLite WAL + RingBuffer + SSE + Prometheus + `--pprof` active):

| Metric | Measured Value |
|---|---|
| Workers Connected | `100 / 100` (`0` connect errors) |
| Submits / Accepted / Errors | `850 / 850 / 0` (`169.84 shares/sec` at `2/s/worker`) |
| Submit RTT Latency (`p50` / `p95` / `p99` / `max`) | `450µs` / `1.377ms` / `4.004ms` / `19.606ms` |
| Resident Memory (`process_resident_memory_bytes`) | `~21.7 MB` RSS (`~2.05 MB` Go heap, `23` goroutines) |
| GBT RPC Latency (`bchpool_gbt_latency_seconds`) | `< 5 ms` (`~23 µs` mean on local MockNode) |

---

## Quick Start (`--demo` mode, No Node Required)

Run the pool with its built-in cryptographic `MockNode` (`regtest` target verification) and connect the CPU miner simulator:

```powershell
# Terminal 1: start the pool in demo mode
# Note: on Windows, use --web 127.0.0.1:18080 if port 8080 is reserved by Hyper-V/WinNAT
go run ./cmd/pool --demo --web 127.0.0.1:18080

# Terminal 2: connect the Stratum v1 CPU simulator
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

Open in your browser:
- **Live SSE Dashboard:** `http://127.0.0.1:18080`
- **Prometheus Metrics:** `http://127.0.0.1:9090/metrics`

---

## Production Deployment (Docker + Pruned BCHN)

Run a full pruned Bitcoin Cash Node (`-prune=550`, keeping disk usage under ~10–15 GB after initial block download) alongside `bch-solo-pool`:

```bash
cp .env.example .env
# Edit .env: set BCH_NETWORK=mainnet, PAYOUT_ADDRESS=bitcoincash:q..., BCHN_RPC_USER, BCHN_RPC_PASS

docker compose -f deploy/docker-compose.yml up -d
# Optional: include Prometheus scraping on 127.0.0.1:9091
docker compose -f deploy/docker-compose.yml --profile monitoring up -d
```

For Raspberry Pi / UmbrelOS one-click packaging, see [`deploy/umbrel/`](deploy/umbrel/README.md).

---

## Load Benchmark & Profiling (`cmd/loadgen` + `pprof`)

```powershell
# Terminal 1: raise per-IP localhost limits, set benchmark share diff, and enable isolated pprof
go run ./cmd/pool --demo --web 127.0.0.1:18080 --diff 1e-7 --max-conns 1000 --submit-rate 5000 --pprof 127.0.0.1:6060

# Terminal 2: simulate 500 concurrent Stratum v1 miners and emit a Markdown table
go run ./cmd/loadgen --target 127.0.0.1:3333 --workers 500 --duration 20s --rate-per-worker 2 --markdown
```

---

## Real BCHN `regtest` E2E Verification

Our CI pipeline (`.github/workflows/ci.yml`) spins up an actual `uphold/bitcoin-cash-node` container in `-regtest` mode, mines 501 blocks to activate BIP34 height rules, builds `bch-solo-pool` and `miner-sim`, mines 2 real blocks through Stratum v1 + BIP320 AsicBoost, and verifies via `bitcoin-cli getblock` that the coinbase pays directly to the pool's CashAddr payout address:

```bash
bash scripts/regtest_e2e.sh
```

---

## Security & Anti-Flood Protections

| Layer | Mechanism |
|---|---|
| Stratum TCP (`:3333`) | `MaxLineBytes = 4096` bounded reader (Slowloris/OOM defense), `5m` read deadlines, per-IP connection cap, Token Bucket submit rate limiter, strike-based temporary IP bans, optional CIDR allowlist (`ALLOW_CIDRS`). |
| Share & Block Validation | Strict hex length checks, BIP320 mask enforcement `(rolled & ^mask) == 0`, per-job duplicate share set, `ntime` bounds, `WorkerDiff` clamped to `NetworkDiff`, exact `big.Int` block target check. |
| Dashboard HTTP (`:8080`) | Strict CSP (`default-src 'self'`, zero `'unsafe-inline'`), `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, zero `innerHTML` in JS. |
| Secrets & `pprof` | `.env` gitignored; RPC passwords and Telegram tokens redacted in `RedactedString()` and stripped from `url.Error`; `pprof` disabled by default and isolated from `http.DefaultServeMux`. |

---

## Configuration Reference

| Env Variable | CLI Flag | Default | Description |
|---|---|---|---|
| `BCH_NETWORK` | `--network` | `mainnet` (`regtest` in `--demo`) | `mainnet` \| `testnet4` \| `chipnet` \| `regtest` |
| `PAYOUT_ADDRESS` | `--payout` | *(required)* | CashAddr or Legacy Base58Check payout address |
| `STRATUM_LISTEN` | `--stratum` | `0.0.0.0:3333` | Stratum v1 TCP bind address |
| `WEB_LISTEN` | `--web` | `127.0.0.1:8080` | Embedded live SSE dashboard address |
| `METRICS_LISTEN` | `--metrics` | `127.0.0.1:9090` | Prometheus `/metrics` HTTP address |
| `PPROF_LISTEN` | `--pprof` | *(disabled)* | Optional isolated `pprof` bind address |
| `BCHN_RPC_URL` | `--rpc-url` | *(required unless `--demo`)* | BCHN JSON-RPC HTTP endpoint |
| `BCHN_RPC_USER` / `PASS` | `--rpc-user` / `--rpc-pass` | *(empty)* | BCHN RPC Basic Auth credentials |
| `BCHN_ZMQ_HASHBLOCK` | `--zmq` | *(optional)* | BCHN ZMQ `hashblock` endpoint (`tcp://host:28332`) |
| `SQLITE_PATH` | `--sqlite` | `./bch-solo-pool.db` | SQLite WAL database path |
| `COINBASE_TAG` | `--tag` | `/bch-solo-pool/` | Arbitrary coinbase scriptSig tag (max 32 bytes) |
| `INITIAL_DIFF` | `--diff` | `1` | Initial share difficulty |
| `MAX_CONNS_PER_IP` | `--max-conns` | `16` | Max concurrent Stratum sockets per IP |
| `SUBMIT_RATE_PER_SEC` | `--submit-rate` | `10` | Per-IP Token Bucket `mining.submit` rate/sec |
| `ALLOW_CIDRS` | `--allow-cidrs` | *(empty = all)* | Comma-separated CIDR allowlist |
| `TELEGRAM_BOT_TOKEN` / `CHAT_ID` | — | *(optional)* | Enable instant block & debounced best-share alerts |

---

## Development & Tests

```powershell
go vet ./...
go test -count=1 -v -race ./...
```

---

## Roadmap

- [x] **Milestone 1:** Project bootstrap, fail-fast configuration, and BCH consensus primitives (`address`, `coinbase`, `merkle`, `header`)
- [x] **Milestone 2:** BCHN RPC + ZMQ client, built-in MockNode, Stratum v1 server (`VarDiff`, BIP320 `version-rolling`), and `cmd/miner-sim`
- [x] **Milestone 3:** Anti-flood guard (`CIDR`, per-IP cap, Token Bucket, strike bans) and pure-Go SQLite (WAL) persistence + sliding-window ring buffer
- [x] **Milestone 4:** Embedded live SSE dashboard (`go:embed`), Poisson lottery odds, Prometheus `/metrics`, and debounced Telegram alerts
- [x] **Milestone 5:** Concurrent Stratum v1 load benchmark (`cmd/loadgen` with p50/p95/p99) and isolated `--pprof` profiling
- [x] **Milestone 6:** Multi-stage `Dockerfile`, pruned BCHN `docker-compose.yml`, Umbrel manifest, real BCHN `regtest` E2E CI, and documentation

## License

[MIT](LICENSE)
