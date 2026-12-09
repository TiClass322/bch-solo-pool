**Language:** **English** | [Русский (Russian Guide)](README.ru.md)

# bch-solo-pool

[![CI](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml/badge.svg)](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](https://go.dev/)
[![CGO](https://img.shields.io/badge/CGO-0%20(Pure--Go)-0ac18e)](#architecture)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A lightweight, pure-Go (`CGO_ENABLED=0`), single-binary **Bitcoin Cash (BCH) Solo Mining Pool** (Stratum v1) built to talk directly to your own pruned Bitcoin Cash Node (`-prune=550`, ~10–15 GB on disk instead of 200+ GB) with **0% pool fees** — if you find a block, the full **3.125 BCH** coinbase reward + fees goes straight to your CashAddr payout address.

> **Reality check:** Solo mining is a statistical lottery (Poisson process), not daily income. Never rent VPS CPU/GPU servers to mine SHA-256 coins — only SHA-256 ASICs (WhatsMiner, Antminer, Bitaxe, NerdQAxe, etc.) have meaningful probability.

---

## Which Setup Path Should You Choose?

| Goal | Guide Section | Requirements | Time to Start |
|---|---|---|---|
| **Test locally without a node or ASIC** | [1. 60-Second Demo Mode](#1-60-second-demo-mode-no-node-or-asic-needed) | Go 1.27+ | ~60 sec |
| **Mine real BCH mainnet on a server / VPS / Linux box** | [2. Production Solo Mining (Docker + Pruned BCHN)](#2-production-solo-mining-docker--pruned-bchn) | Docker + 20 GB disk + 4 GB RAM | ~5 min + IBD sync |
| **Connect WhatsMiner / Antminer / Bitaxe / NerdQAxe** | [3. Connecting Real Miners](#3-connecting-real-miners) | Running pool + miner on LAN/Internet | ~2 min |
| **Run without Docker (Windows / Linux / Raspberry Pi)** | [4. Standalone Binary (No Docker)](#4-standalone-binary-no-docker) | Go 1.27+ (+ BCHN node for mainnet) | ~2 min |
| **One-click on UmbrelOS** | [`deploy/umbrel/`](deploy/umbrel/README.md) | UmbrelOS + Bitcoin Cash Node app | ~3 min |

---

## Architecture

```mermaid
flowchart LR
    subgraph Miners["Miners (Stratum v1 / TCP :3333)"]
        ASIC["WhatsMiner / Antminer / Bitaxe / NerdQAxe"]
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
- **Strictly Non-SegWit:** Bitcoin Cash does not use Segregated Witness. `getblocktemplate` sends `"rules": []` (never `"segwit"`), coinbase transactions contain zero witness commitments, canonical transaction ordering (CTOR) is preserved in Merkle branches, and coinbase byte length is padded to `>= 65` bytes to satisfy BCH's May 2023 minimum transaction size rule.
- **Exact Consensus Primitives:** Full CashAddr (`bitcoincash:`, `bchtest:`, `bchreg:`, P2PKH-20, P2SH-20, P2SH-32) Polymod & Legacy Base58Check decoding, BIP34 minimal CScript height encoding (`OP_1..OP_16` for heights `1..16` + sign-bit padding), Stratum `prevhash` 4-byte word swapping, and exact 256-bit `*big.Int` block target verification.
- **BIP320 AsicBoost (`version-rolling`):** Negotiates `0x1fffe000` (with `min-bit-count` check) via `mining.configure` and validates incoming `version_bits` strictly inside the negotiated mask for both share verification and full block assembly. Also supports `mining.ping` and `mining.suggest_difficulty`.
- **Node Chain Safety Check:** On startup in non-demo mode, verifies `getblockchaininfo.chain` matches `BCH_NETWORK` (fail-closed if misconfigured).
- **Pure-Go Everywhere (`CGO_ENABLED=0`):** Zero C toolchains required — compiles statically for `linux/amd64`, `linux/arm64` (Raspberry Pi / Umbrel), and `windows/amd64` using pure-Go `go-zeromq/zmq4`, `modernc.org/sqlite`, and `prometheus/client_golang`.

---

## 1. 60-Second Demo Mode (No Node or ASIC Needed)

Run the pool with its built-in cryptographic `MockNode` (`regtest` block/target validation) and point the bundled CPU Stratum simulator at it:

### Windows (PowerShell 5.1+)
> **Why `18080` on Windows?** Windows 11 Hyper-V / WinNAT often reserves TCP port `8080` (`WSAEACCES`), so bind `--web` to `127.0.0.1:18080`.

```powershell
# Terminal 1: start the pool in demo mode
go run ./cmd/pool --demo --web 127.0.0.1:18080

# Terminal 2: start the Stratum v1 CPU miner simulator (finds real demo blocks in seconds)
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

### Linux / macOS
```bash
# Terminal 1: start the pool in demo mode
go run ./cmd/pool --demo

# Terminal 2: connect the CPU miner simulator
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

Open in your browser:
- **Live SSE Dashboard:** `http://127.0.0.1:18080` (Windows) or `http://127.0.0.1:8080` (Linux/macOS)
- **JSON Status API:** `http://127.0.0.1:18080/api/status`
- **Prometheus Metrics:** `http://127.0.0.1:9090/metrics`

---

## 2. Production Solo Mining (Docker + Pruned BCHN)

Runs an official `uphold/bitcoin-cash-node` container in pruned mode (`-prune=550`, ~10–15 GB disk) alongside `bch-solo-pool`.

### Step 1: Clone & Create `.env`
```bash
git clone https://github.com/TiClass322/bch-solo-pool.git
cd bch-solo-pool
cp .env.example .env
```

Edit `.env` carefully before starting:
```ini
BCH_NETWORK=mainnet
# Replace with YOUR real Bitcoin Cash wallet address (e.g. Electron Cash, Selene, Paytaca, hardware wallet):
PAYOUT_ADDRESS=bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a

# Choose strong unique credentials (letters/numbers only, no # or spaces):
BCHN_RPC_USER=bchsolo_rpc
BCHN_RPC_PASS=replace_with_a_long_random_password_here

# Host ports for Web UI & Prometheus (bound to 127.0.0.1 only for security)
WEB_PORT=8080
METRICS_PORT=9090
```

> **Never use the placeholder address from `--demo` (`bchreg:...`) on mainnet** — the pool validates the address prefix and refuses to start if it does not match `BCH_NETWORK`.

### Step 2: Start BCHN + Pool
Always pass `--env-file .env` because the Compose file lives under `deploy/`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
```
Optional: include Prometheus scraping on `127.0.0.1:9091`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml --profile monitoring up -d --build
```

### Step 3: Wait for BCHN Initial Block Download (IBD)
While BCHN is syncing headers and blocks, its RPC healthcheck may wait or `getblocktemplate` will report `"Bitcoin Cash Node is downloading blocks..."` until sync catches up (takes several hours on first run, using ~10–15 GB disk due to `-prune=550`).

Check BCHN sync progress anytime:
```bash
source .env
docker exec bch-node bitcoin-cli -rpcuser="$BCHN_RPC_USER" -rpcpassword="$BCHN_RPC_PASS" getblockchaininfo
```
Look at `"verificationprogress"` (`1.0` / `0.9999+` = fully synced) and `"initialblockdownload": false`.

Check pool logs:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml logs -f bch-solo-pool
```
Once synced, you will see `new block template height=...` and `Stratum v1 server listening addr=[::]:3333`.

### Step 4: Access the Web Dashboard Safely
By default `deploy/docker-compose.yml` binds the dashboard to `127.0.0.1:8080` so your telemetry stays private.
If your pool runs on a remote VPS, open it via an SSH tunnel from your local PC:
```bash
ssh -N -L 18080:127.0.0.1:8080 user@YOUR_SERVER_IP
```
Then open `http://127.0.0.1:18080` in your local browser.

---

## 3. Connecting Real Miners

Supports **WhatsMiner**, **Antminer**, **Bitaxe**, **NerdQAxe**, **Avalon**, **cgminer**, **bfgminer**, and any standard Stratum v1 miner (with or without BIP320 `version-rolling` AsicBoost).

| Field in Miner Web UI | What to Enter | Notes |
|---|---|---|
| **Pool / URL** | `stratum+tcp://<POOL_IP>:3333` | On LAN: server local IP (e.g. `192.168.1.50`). On VPS: server public IP. Open TCP port `3333` in firewall (`ufw allow 3333/tcp`). |
| **Worker / User** | `whatsminer-01` (or `rig1`) | Any readable worker name (max 64 ASCII chars). Payout still goes to `PAYOUT_ADDRESS`! |
| **Password** | `x` | Required by some firmwares, not used for auth. |

### Recommended Starting Difficulty (`INITIAL_DIFF`)
The pool runs automatic **VarDiff** (targets 1 share every ~10 seconds, retargeting every 6 shares), so any device adjusts automatically within a minute. Setting a good starting `INITIAL_DIFF` prevents a brief share flood right after connect:

| Hardware Class | Approx. Hashrate | Recommended `INITIAL_DIFF` |
|---|---|---|
| NerdMiner / ESP32 | ~50–300 kH/s | `0.0001` |
| Bitaxe (Ultra / Supra / Gamma) | 0.5–1.5 TH/s | `512` |
| NerdQAxe++ | 4–6 TH/s | `2048` |
| Big ASIC (WhatsMiner / Antminer S19/S21) | 80–200 TH/s | `16384` |

### Restrict Stratum Access to Your Own IP (Recommended)
If you run on a public VPS, set `ALLOW_CIDRS` in `.env` so random bots and scanners cannot even connect to port `3333`:
```ini
# Example: allow your home/farm static IP + LAN
ALLOW_CIDRS=203.0.113.45/32,192.168.1.0/24
```

---

## 4. Standalone Binary (No Docker)

If you already run a Bitcoin Cash Node (`bitcoind`) locally or on another machine on your LAN:

1. Ensure your `bitcoin.conf` on BCHN includes:
   ```ini
   server=1
   prune=550
   txindex=0
   rpcuser=bchsolo
   rpcpassword=your_strong_password
   rpcbind=127.0.0.1
   rpcallowip=127.0.0.1
   zmqpubhashblock=tcp://127.0.0.1:28332
   ```
2. Build the static binary (`CGO_ENABLED=0`, no C compiler needed):
   ```bash
   # Linux / macOS:
   CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bch-solo-pool ./cmd/pool
   ./bch-solo-pool --help
   ```
   ```powershell
   # Windows PowerShell:
   $env:CGO_ENABLED="0"; go build -trimpath -ldflags="-s -w" -o bch-solo-pool.exe ./cmd/pool
   .\bch-solo-pool.exe --help
   ```
3. Run against BCHN:
   ```bash
   ./bch-solo-pool \
     --network mainnet \
     --payout "bitcoincash:q..." \
     --rpc-url "http://127.0.0.1:8332" \
     --rpc-user "bchsolo" \
     --rpc-pass "your_strong_password" \
     --zmq "tcp://127.0.0.1:28332" \
     --stratum "0.0.0.0:3333" \
     --web "127.0.0.1:8080"
   ```

---

## 5. Optional Telegram Alerts

Get instant alerts when a **Solo Block is found** (never debounced) and periodic **New All-Time Best Share** notifications (5-minute cooldown):

1. Open `@BotFather` in Telegram → send `/newbot` → copy the **Bot Token** (`123456:ABC-...`).
2. Send at least one message (`/start`) to your new bot.
3. Get your numeric Chat ID from `@userinfobot` (or `https://api.telegram.org/bot<TOKEN>/getUpdates`).
4. Set in `.env`:
   ```ini
   TELEGRAM_BOT_TOKEN=123456:ABC-DEF...
   TELEGRAM_CHAT_ID=123456789
   ```
5. Restart the pool — logs will show `Telegram alerts enabled`. Tokens are always masked in logs.

---

## 6. Measured Performance & Resource Footprint

Measured on Windows 11 (`go1.27.0`, 100 concurrent virtual Stratum miners, SQLite WAL + RingBuffer + SSE + Prometheus + `--pprof` active):

| Metric | Measured Value |
|---|---|
| Workers Connected | `100 / 100` (`0` connect errors) |
| Submits / Accepted / Errors | `850 / 850 / 0` (`169.84 shares/sec` at `2/s/worker`) |
| Submit RTT Latency (`p50` / `p95` / `p99` / `max`) | `450µs` / `1.377ms` / `4.004ms` / `19.606ms` |
| Resident Memory (`process_resident_memory_bytes`) | `~21.7 MB` RSS (`~2.05 MB` Go heap, `23` goroutines) |
| GBT RPC Latency (`bchpool_gbt_latency_seconds`) | `< 5 ms` (`~23 µs` mean on local MockNode) |

### Run Your Own Load Benchmark (`cmd/loadgen` + `pprof`)
```powershell
# Terminal 1: raise per-IP localhost limits and set low share diff for localhost loadgen
go run ./cmd/pool --demo --web 127.0.0.1:18080 --diff 1e-7 --max-conns 1000 --submit-rate 5000 --pprof 127.0.0.1:6060

# Terminal 2: simulate 500 concurrent Stratum v1 miners and emit a Markdown table
go run ./cmd/loadgen --target 127.0.0.1:3333 --workers 500 --duration 20s --rate-per-worker 2 --markdown
```

---

## 7. Real BCHN `regtest` E2E Verification & Tests

Run unit + race detector tests locally:
```powershell
go vet ./...
go test -count=1 -v -race ./...
```

Run the real Bitcoin Cash Node Docker `regtest` end-to-end test (spins up `uphold/bitcoin-cash-node -regtest`, activates BIP34 at height 501, mines 2 real blocks via Stratum v1 + BIP320 AsicBoost, verifies coinbase payout via `bitcoin-cli getblock`):
```bash
bash scripts/regtest_e2e.sh
```

---

## 8. Security & Anti-Flood Protections

| Layer | Mechanism |
|---|---|
| Stratum TCP (`:3333`) | `MaxLineBytes = 4096` bounded reader (Slowloris/OOM defense), `5m` read deadlines, per-IP connection cap, Token Bucket submit rate limiter, strike-based temporary IP bans, optional CIDR allowlist (`ALLOW_CIDRS`). |
| Share & Block Validation | Strict hex checks, BIP320 mask + `min-bit-count` enforcement, per-job duplicate share set, `ntime` bounds, expiring VarDiff grace window, `WorkerDiff` clamped to `NetworkDiff`, exact `big.Int` block target check. |
| Dashboard HTTP (`:8080`) | Strict CSP (`default-src 'self'`, zero `'unsafe-inline'`), `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, zero `innerHTML` in JS, SSE event throttling + max 64 clients. |
| Secrets & `pprof` | `.env` gitignored; RPC passwords, embedded RPC URL passwords, and Telegram tokens redacted in `RedactedString()` and stripped from errors; `pprof` disabled by default and isolated from `http.DefaultServeMux`. |

---

## 9. Configuration Reference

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
| `WEB_PORT` / `METRICS_PORT` | — *(Compose only)* | `8080` / `9090` | Host port bindings for `deploy/docker-compose.yml` |

---

## 10. Troubleshooting

- **Windows `bind: An attempt was made to access a socket in a way forbidden by its access permissions` on port `8080`:**  
  Port `8080` is reserved by Windows WinNAT/Hyper-V. Run with `--web 127.0.0.1:18080` (CLI) or set `WEB_PORT=18080` in `.env` (Docker Compose).
- **`BCHN network mismatch` on startup:**  
  `BCH_NETWORK` does not match the chain your BCHN node is running (e.g., node is `main`, pool set to `regtest`). Match both `BCH_NETWORK` and `PAYOUT_ADDRESS` to the node's chain.
- **`initial getblocktemplate failed ... downloading blocks`:**  
  Your BCHN node is still completing Initial Block Download (IBD). Wait until `verificationprogress` reaches `~1.0` (`getblockchaininfo`).
- **Miner connects and immediately gets disconnected / banned (`connection rejected by guard`):**  
  Check `ALLOW_CIDRS` (must include miner's public/LAN IP), or if many devices are behind one NAT router, increase `MAX_CONNS_PER_IP` and `SUBMIT_RATE_PER_SEC`.

---

## License

[MIT](LICENSE)
