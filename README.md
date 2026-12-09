# bch-solo-pool

[![CI](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml/badge.svg)](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/TiClass322/bch-solo-pool)](https://github.com/TiClass322/bch-solo-pool/releases/latest)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](https://go.dev/)
[![CGO](https://img.shields.io/badge/CGO-0%20(Pure--Go)-0ac18e)](#english)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Language / Язык:** [English](#english) | [Русский](#русский)

![bch-solo-pool live Stratum Workbench dashboard](docs/dashboard.png)

---

## English

A lightweight, pure-Go (`CGO_ENABLED=0`), single-binary **Bitcoin Cash (BCH) Solo Mining Pool** (Stratum v1) built to talk directly to your own pruned Bitcoin Cash Node (`-prune=550`, ~10–15 GB on disk instead of 200+ GB) with **0% pool fees** — if your miner finds a block, the full **3.125 BCH** coinbase reward + fees goes straight to your CashAddr payout address.

> **Reality check:** Solo mining is a statistical lottery (Poisson process), not steady daily income. Renting ordinary CPU/GPU VPS servers to mine SHA-256 coins is pointless — only SHA-256 ASICs (WhatsMiner, Antminer, Bitaxe, NerdQAxe, etc.) have meaningful probability.

### Which Setup Path Should You Choose?

| Goal | Section | Requirements | Time to Start |
|---|---|---|---|
| **Test locally without a node or ASIC** | [1. 60-Second Demo Mode](#1-60-second-demo-mode-no-node-or-asic-needed) | Go 1.27+ | ~60 sec |
| **Mine real BCH mainnet on a server / VPS / Linux box** | [2. Production Solo Mining (Docker + Pruned BCHN)](#2-production-solo-mining-docker--pruned-bchn) | Docker + 20 GB disk + 4 GB RAM | ~5 min + IBD sync |
| **Connect WhatsMiner / Antminer / Bitaxe / NerdQAxe** | [3. Connecting Real Miners](#3-connecting-real-miners) | Running pool + miner | ~2 min |
| **Run without Docker (Pre-built / Binary)** | [4. Standalone Binary (No Docker)](#4-standalone-binary-no-docker) | Pre-built archive (or Go 1.27+) + BCHN node | ~2 min |
| **One-click on UmbrelOS** | [`deploy/umbrel/`](deploy/umbrel/README.md) | UmbrelOS + Bitcoin Cash Node app | ~3 min |

### Architecture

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
        WEB["Embedded Workbench UI (go:embed) + SSE (/api/events)"]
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

#### BCH-Native Design Choices
- **Strictly Non-SegWit:** Bitcoin Cash does not use Segregated Witness. `getblocktemplate` sends `"rules": []` (never `"segwit"`), coinbase transactions contain zero witness commitments, canonical transaction ordering (CTOR) is preserved in Merkle branches, and coinbase byte length is padded to `>= 65` bytes to satisfy BCH's May 2023 minimum transaction size rule.
- **Exact Consensus Primitives:** Full CashAddr (`bitcoincash:`, `bchtest:`, `bchreg:`, P2PKH-20, P2SH-20, P2SH-32) Polymod & Legacy Base58Check decoding, BIP34 minimal CScript height encoding (`OP_1..OP_16` for heights `1..16` + sign-bit padding), Stratum `prevhash` 4-byte word swapping, and exact 256-bit `*big.Int` block target verification.
- **BIP320 AsicBoost (`version-rolling`):** Negotiates `0x1fffe000` (with `min-bit-count` validation) via `mining.configure` and enforces negotiated bits in both share verification and full block assembly. Also supports `mining.ping` and `mining.suggest_difficulty`.
- **Node Chain Safety Check:** On startup in non-demo mode, verifies `getblockchaininfo.chain` matches `BCH_NETWORK` (fail-closed if misconfigured).
- **Pure-Go Everywhere (`CGO_ENABLED=0`):** Zero C toolchains required — builds statically for `linux/amd64`, `linux/arm64` (Raspberry Pi / Umbrel), and `windows/amd64`.
- **Interactive Stratum Workbench UI:** Embedded zero-dependency dashboard (`go:embed`, strict `default-src 'self'` CSP, zero `innerHTML`) featuring Dark/Light themes, sidebar navigation (`Overview`, `Workers`, `Blocks`, `API Inspector`), `1h`/`6h`/`24h` effective hashrate chart, worker filter, and a built-in Pool API explorer with live SSE event stream.

---

### 1. 60-Second Demo Mode (No Node or ASIC Needed)

Run the pool with its built-in cryptographic `MockNode` (`regtest` block/target verification) and connect the bundled CPU Stratum simulator:

#### Windows (PowerShell 5.1+)
> **Why `18080` on Windows?** Windows 11 Hyper-V / WinNAT often reserves TCP port `8080` (`WSAEACCES`), so bind `--web` to `127.0.0.1:18080`.

```powershell
# Terminal 1: start the pool in demo mode
go run ./cmd/pool --demo --web 127.0.0.1:18080

# Terminal 2: start the Stratum v1 CPU miner simulator (finds real demo blocks in seconds)
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

#### Linux / macOS
```bash
# Terminal 1: start the pool in demo mode
go run ./cmd/pool --demo

# Terminal 2: connect the CPU miner simulator
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

Open in your browser:
- **Live Workbench Dashboard (Dark/Light + API Inspector):** `http://127.0.0.1:18080` (Windows) or `http://127.0.0.1:8080` (Linux/macOS)
- **JSON Status API:** `http://127.0.0.1:18080/api/status`
- **Prometheus Metrics:** `http://127.0.0.1:9090/metrics`

---

### 2. Production Solo Mining (Docker + Pruned BCHN)

Runs an official `uphold/bitcoin-cash-node` container in pruned mode (`-prune=550`, ~10–15 GB disk) alongside `bch-solo-pool`.

#### Step 1: Clone & Create `.env`
```bash
git clone https://github.com/TiClass322/bch-solo-pool.git
cd bch-solo-pool
cp .env.example .env
```

Edit `.env` before starting:
```ini
BCH_NETWORK=mainnet
# Replace with YOUR real Bitcoin Cash wallet address (Electron Cash, Selene, Paytaca, hardware wallet):
PAYOUT_ADDRESS=bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a

# Choose strong unique credentials (letters/numbers only, no # or spaces):
BCHN_RPC_USER=bchsolo_rpc
BCHN_RPC_PASS=replace_with_a_long_random_password_here

# Host ports for Web UI & Prometheus (bound to 127.0.0.1 only for security)
WEB_PORT=8080
METRICS_PORT=9090
```

> **Never use a `bchreg:` placeholder address on mainnet** — the pool validates address prefixes and refuses to start if mismatched.

#### Step 2: Start BCHN + Pool
Always pass `--env-file .env` because the Compose file lives in `deploy/`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
```
Optional: include Prometheus scraping on `127.0.0.1:9091`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml --profile monitoring up -d --build
```

#### Step 3: Wait for BCHN Initial Block Download (IBD)
While BCHN syncs headers and blocks (~10–15 GB disk with `-prune=550`), `getblocktemplate` reports `"Bitcoin Cash Node is downloading blocks..."` until sync finishes.

Check sync progress anytime:
```bash
source .env
docker exec bch-node bitcoin-cli -rpcuser="$BCHN_RPC_USER" -rpcpassword="$BCHN_RPC_PASS" getblockchaininfo
```
Wait until `"verificationprogress"` approaches `0.9999+` / `1` and `"initialblockdownload": false`.

Check pool logs:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml logs -f bch-solo-pool
```
Once ready, logs show `new block template height=...` and `Stratum v1 server listening addr=[::]:3333`.

#### Step 4: Open the Dashboard Safely via SSH Tunnel
`deploy/docker-compose.yml` binds the dashboard to `127.0.0.1:8080` so telemetry stays private. On a remote VPS, open it via SSH port forwarding:
```bash
ssh -N -L 18080:127.0.0.1:8080 user@YOUR_SERVER_IP
```
Then visit `http://127.0.0.1:18080` in your local browser.

---

### 3. Connecting Real Miners

Protocol compatibility covers standard Stratum v1 and BIP320 AsicBoost dialects (`Antminer/cgminer`, `WhatsMiner/btminer`, `Bitaxe/ESP-Miner`, `NerdMiner`, `bfgminer`).

> **Verification Status & Hardware Notice:**
> - **Verified in CI & tests:** Multi-transaction **CTOR** blocks (with real mempool transactions & fees), Merkle branches, CashAddr coinbase payouts, restart persistence, **BIP320 AsicBoost**, and legacy Stratum v1 against a real **`uphold/bitcoin-cash-node`** container in `-regtest` mode, plus protocol-level ASIC firmware dialect tests, `-race`, and `govulncheck`.
> - **Physical ASIC disclaimer:** Hardware, ASIC firmware, and host environments almost certainly differ between the author and users, and this pool has **not yet been tested by the author on physical ASIC hardware in mainnet**. Always test locally on your own setup first (`--demo`, `testnet4`/`chipnet`, or a monitored 1–2 hour run on mainnet verifying `Rejected = 0`, low `Stale`, and matching `1h` effective hashrate vs. your miner's UI). If any issues or firmware quirks appear, please report them with logs in **GitHub Issues** or adapt/fix them for your hardware using an AI coding assistant (PRs welcome).

| Field in Miner Web UI | What to Enter | Notes |
|---|---|---|
| **Pool / URL** | `stratum+tcp://<POOL_IP>:3333` | LAN: server local IP (e.g. `192.168.1.50`). VPS: public IP (allow TCP port `3333` in firewall, e.g. `ufw allow 3333/tcp`). |
| **Worker / User** | `whatsminer-01` (or `rig1`) | Display name up to 64 ASCII chars. Rewards always go to `PAYOUT_ADDRESS`. |
| **Password** | `x` | Required by most firmwares, not used for auth. |

#### Recommended Starting Difficulty (`INITIAL_DIFF`)
Automatic **VarDiff** targets 1 share every ~10 seconds (retargeting every 6 shares), so any device adapts within a minute. Setting a matching `INITIAL_DIFF` prevents an initial share spike on connect:

| Hardware Class | Approx. Hashrate | Recommended `INITIAL_DIFF` |
|---|---|---|
| NerdMiner / ESP32 | ~50–300 kH/s | `0.0001` |
| Bitaxe (Ultra / Supra / Gamma) | 0.5–1.5 TH/s | `512` |
| NerdQAxe++ | 4–6 TH/s | `2048` |
| Large ASIC (WhatsMiner / Antminer S19/S21) | 80–200 TH/s | `16384` |

#### Restrict Public Port `3333` with `ALLOW_CIDRS`
On a public VPS, restrict Stratum connections to your own farm/home IP:
```ini
ALLOW_CIDRS=203.0.113.45/32,192.168.1.0/24
```

---

### 4. Standalone Binary (No Docker)

You can download pre-built static binaries (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`) directly from [**GitHub Releases**](https://github.com/TiClass322/bch-solo-pool/releases/latest) (or pull the multi-arch container image `ghcr.io/ticlass322/bch-solo-pool:latest`), or build from source with zero C dependencies.

1. Configure `bitcoin.conf` on your BCHN node:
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
2. Build the static binary (`CGO_ENABLED=0`):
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
3. Run:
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

### 5. Optional Telegram Alerts

1. Open `@BotFather` in Telegram → `/newbot` → copy the **Bot Token**.
2. Open your new bot and send `/start`.
3. Get your numeric **Chat ID** via `@userinfobot`.
4. Add both to `.env` (`TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID`) and restart the pool. Block-found alerts fire immediately; best-share alerts debounce at 5 minutes.

---

### 6. Performance, Load Benchmark & E2E Verification

Measured on Windows 11 (`go1.27.0`, 100 concurrent virtual Stratum miners, SQLite WAL + RingBuffer + SSE + Prometheus + `--pprof`):

| Metric | Measured Value |
|---|---|
| Workers Connected | `100 / 100` (`0` connect errors) |
| Submits / Accepted / Errors | `850 / 850 / 0` (`169.84 shares/sec` at `2/s/worker`) |
| Submit RTT Latency (`p50` / `p95` / `p99` / `max`) | `450µs` / `1.377ms` / `4.004ms` / `19.606ms` |
| Resident Memory (`process_resident_memory_bytes`) | `~21.7 MB` RSS (`~2.05 MB` Go heap, `23` goroutines) |
| GBT RPC Latency (`bchpool_gbt_latency_seconds`) | `< 5 ms` (`~23 µs` mean on local MockNode) |

```powershell
# Load benchmark (localhost limits raised for loadgen):
go run ./cmd/pool --demo --web 127.0.0.1:18080 --diff 1e-7 --max-conns 1000 --submit-rate 5000 --pprof 127.0.0.1:6060
go run ./cmd/loadgen --target 127.0.0.1:3333 --workers 500 --duration 20s --rate-per-worker 2 --markdown

# Unit & race tests:
go vet ./...
go test -count=1 -v -race ./...
```

Real BCHN `-regtest` Docker end-to-end test (mines 501 blocks + 2 real Stratum blocks + verifies coinbase payout via `bitcoin-cli`):
```bash
bash scripts/regtest_e2e.sh
```

---

### 7. Security & Configuration Reference

| Env Variable | CLI Flag | Default | Description |
|---|---|---|---|
| `BCH_NETWORK` | `--network` | `mainnet` (`regtest` in `--demo`) | `mainnet` \| `testnet4` \| `chipnet` \| `regtest` |
| `PAYOUT_ADDRESS` | `--payout` | *(required)* | CashAddr or Legacy Base58Check payout address |
| `STRATUM_LISTEN` | `--stratum` | `0.0.0.0:3333` | Stratum v1 TCP bind address |
| `WEB_LISTEN` | `--web` | `127.0.0.1:8080` | Embedded Workbench dashboard & SSE address |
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
| `TELEGRAM_BOT_TOKEN` / `CHAT_ID` | — | *(optional)* | Block & debounced best-share alerts |
| `WEB_PORT` / `METRICS_PORT` | — *(Compose only)* | `8080` / `9090` | Host port bindings in `deploy/docker-compose.yml` |

#### Troubleshooting
- **Windows port `8080` `access permissions` (`WSAEACCES`):** Use `--web 127.0.0.1:18080` or set `WEB_PORT=18080` in `.env`.
- **`BCHN network mismatch`:** Align `BCH_NETWORK` and `PAYOUT_ADDRESS` with your node (`main` / `test4` / `chipnet` / `regtest`).
- **`downloading blocks`:** Wait for BCHN IBD (`getblockchaininfo` → `verificationprogress ~ 1.0`).
- **`connection rejected by guard`:** Add your miner's IP/subnet to `ALLOW_CIDRS` or raise `MAX_CONNS_PER_IP` / `SUBMIT_RATE_PER_SEC` behind NAT.

---

[↑ Back to top / К выбору языка](#bch-solo-pool)

## Русский

Лёгкий **соло-пул для Bitcoin Cash (BCH)** на чистом Go (`CGO_ENABLED=0`, один статический бинарник, протокол Stratum v1). Работает напрямую с вашей собственной обрезанной нодой **Bitcoin Cash Node** (`-prune=550` — около **10–15 ГБ** на диске вместо 200+ ГБ) с **комиссией 0%**: если ваш майнер находит блок, вся награда (**3.125 BCH** + комиссии транзакций) целиком уходит сразу на ваш CashAddr-адрес.

> **Важно понимать:** соло-майнинг — это чистая математическая лотерея (пуассоновский процесс), а не стабильный ежедневный доход. Арендовать обычные VPS/серверы без ASIC бессмысленно — на CPU/GPU вероятность найти блок SHA-256 практически нулевая. Пул предназначен для подключения реальных SHA-256 ASIC-майнеров (WhatsMiner, Antminer, Bitaxe, NerdQAxe и др.).

### Какой сценарий выбрать?

| Ваша задача | Раздел инструкции | Что нужно | Время запуска |
|---|---|---|---|
| **Посмотреть и протестировать локально за 1 минуту** | [1. Быстрый демо-режим (`--demo`)](#1-быстрый-демо-режим-за-1-минуту-без-ноды-и-asic) | Только Go 1.27+ | ~1 минута |
| **Боевой запуск в майнет (Docker + обрезанная нода BCHN)** | [2. Продакшн-запуск: Docker + обрезанная нода BCHN](#2-продакшн-запуск-docker--обрезанная-нода-bchn) | Docker + 20 ГБ диска + 4 ГБ RAM | ~5 мин + синхронизация ноды |
| **Подключить WhatsMiner / Antminer / Bitaxe / NerdQAxe** | [3. Подключение реальных майнеров](#3-подключение-реальных-майнеров) | Запущенный пул + майнер | ~2 минуты |
| **Запуск без Docker (готовый бинарник)** | [4. Запуск без Docker (отдельный бинарник)](#4-запуск-без-docker-отдельный-бинарник) | Архив из Releases (или Go 1.27+) + нода BCHN | ~2 минуты |
| **Установка в 1 клик на UmbrelOS** | [`deploy/umbrel/`](deploy/umbrel/README.md) | UmbrelOS + нода Bitcoin Cash | ~3 минуты |

### Архитектура

- **Строго без SegWit:** в Bitcoin Cash нет Segregated Witness. Запрос `getblocktemplate` передаёт `"rules": []`, в coinbase нет witness commitment, сохраняется канонический порядок транзакций **CTOR**, а coinbase автоматически дополняется минимум до **65 байт** (правило BCH от мая 2023 года).
- **Точная криптография и адресация:** полная проверка CashAddr (`bitcoincash:`, `bchtest:`, `bchreg:`, P2PKH-20, P2SH-20, P2SH-32) через Polymod и Legacy Base58Check, минимальная кодировка высоты блока BIP34 (`OP_1..OP_16` для `1..16` + знаковый байт `0x00`), Stratum-перестановка `prevhash` и точное сравнение 256-битного таргета через `*big.Int`.
- **BIP320 AsicBoost (`version-rolling`):** согласование маски `0x1fffe000` (с проверкой `min-bit-count`), валидация `version_bits` и при проверке шар, и при сборке блока. Также поддержаны `mining.ping` и `mining.suggest_difficulty`.
- **Защита от перепутанной сети:** при подключении к реальной ноде BCHN пул проверяет, что `getblockchaininfo.chain` совпадает с `BCH_NETWORK`.
- **Ноль C-зависимостей (`CGO_ENABLED=0`):** статическая сборка без GCC под `linux/amd64`, `linux/arm64` (Raspberry Pi / Umbrel) и `windows/amd64`.
- **Обновлённый веб-интерфейс (Stratum Workbench):** встроенный дашборд (`go:embed`, строгий CSP `default-src 'self'`, без `innerHTML`) с переключением тёмной и светлой темы, боковой навигацией (`Overview`, `Workers`, `Blocks`, `API Inspector`), графиком хешрейта `1h`/`6h`/`24h`, поиском по воркерам и встроенным инспектором Pool API + живым логом SSE-событий.

---

### 1. Быстрый демо-режим за 1 минуту (без ноды и ASIC)

Встроенный режим `--demo` поднимает криптографическую `MockNode` (правила `regtest`) и позволяет сразу увидеть работу пула, дашборда и нахождение тестовых блоков с помощью CPU-симулятора.

#### Windows (PowerShell 5.1+)
> **Почему порт `18080` на Windows?** В Windows 11 порт `8080` часто зарезервирован системой (Hyper-V / WinNAT), что вызывает ошибку `access permissions` (`WSAEACCES`). Используйте `--web 127.0.0.1:18080`.

```powershell
# Терминал 1: запуск пула в демо-режиме
go run ./cmd/pool --demo --web 127.0.0.1:18080

# Терминал 2: запуск CPU-симулятора Stratum v1 (найдёт первые демо-блоки за несколько секунд)
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

#### Linux / macOS
```bash
# Терминал 1: запуск пула в демо-режиме
go run ./cmd/pool --demo

# Терминал 2: подключение CPU-симулятора
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

Откройте в браузере:
- **Веб-дашборд (Dark/Light + API Inspector):** `http://127.0.0.1:18080` (Windows) или `http://127.0.0.1:8080` (Linux/macOS)
- **JSON API статуса:** `http://127.0.0.1:18080/api/status`
- **Метрики Prometheus:** `http://127.0.0.1:9090/metrics`

---

### 2. Продакшн-запуск: Docker + обрезанная нода BCHN

Самый надёжный способ для реального соло-майнинга: Docker Compose автоматически поднимет официальную ноду `uphold/bitcoin-cash-node` с `-prune=550` (займёт ~10–15 ГБ диска после синхронизации) и сам `bch-solo-pool`.

#### Шаг 1: Скачайте репозиторий и создайте файл `.env`
```bash
git clone https://github.com/TiClass322/bch-solo-pool.git
cd bch-solo-pool
cp .env.example .env
```

Откройте `.env` в редакторе (например, `nano .env`) и обязательно поменяйте:
```ini
BCH_NETWORK=mainnet
# Укажите ВАШ настоящий адрес кошелька Bitcoin Cash (Electron Cash, Paytaca, Selene, аппаратный кошелёк):
PAYOUT_ADDRESS=bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a

# Придумайте надёжный логин и пароль для связи пула с нодой (без пробелов и символа #):
BCHN_RPC_USER=bchsolo_rpc
BCHN_RPC_PASS=super_long_random_password_12345

# Порты для веб-панели и Prometheus (открыты только на 127.0.0.1)
WEB_PORT=8080
METRICS_PORT=9090
```

> **Никогда не оставляйте тестовый адрес `bchreg:...` для `mainnet`!** Пул проверит формат адреса при старте и сразу остановится с ошибкой, если адрес не от нужной сети.

#### Шаг 2: Запустите ноду и пул
Обязательно указывайте `--env-file .env`, так как compose-файл лежит в папке `deploy/`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
```
Если хотите также поднять Prometheus на `127.0.0.1:9091`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml --profile monitoring up -d --build
```

#### Шаг 3: Дождитесь синхронизации ноды BCHN (IBD)
При первом запуске нода должна скачать и проверить цепочку блоков (в режиме `-prune=550` старые блоки удаляются на лету, остаётся ~10–15 ГБ). Пока идёт синхронизация, пул ждёт готовности ноды (`getblocktemplate` работает только после синхронизации).

Проверить прогресс синхронизации ноды:
```bash
source .env
docker exec bch-node bitcoin-cli -rpcuser="$BCHN_RPC_USER" -rpcpassword="$BCHN_RPC_PASS" getblockchaininfo
```
Смотрите поля `"verificationprogress"` (должно дойти до `0.9999+` / `1`) и `"initialblockdownload": false`.

Посмотреть логи пула:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml logs -f bch-solo-pool
```
Когда нода синхронизируется, в логах появятся строки `new block template height=...` и `Stratum v1 server listening addr=[::]:3333`.

#### Шаг 4: Как безопасно открыть веб-дашборд с VPS
Веб-интерфейс специально привязан к `127.0.0.1:8080`, чтобы никто посторонний из интернета не смотрел вашу статистику.
Если пул стоит на удалённом сервере, пробросьте порт к себе на компьютер по SSH:
```bash
ssh -N -L 18080:127.0.0.1:8080 user@IP_ВАШЕГО_СЕРВЕРА
```
После этого откройте в браузере на своём ПК: `http://127.0.0.1:18080`.

---

### 3. Подключение реальных майнеров

Пул реализует стандартный протокол Stratum v1 и BIP320 AsicBoost (покрыты диалекты **WhatsMiner / btminer**, **Antminer / cgminer**, **Bitaxe / ESP-Miner**, **NerdQAxe**, **NerdMiner**).

> **Статус проверки и важное предупреждение для владельцев ASIC:**
> - **Что уже проверено на 100%:** сборка **непустых CTOR-блоков** с реальными транзакциями и комиссиями из мемпула, Merkle-ветки, CashAddr coinbase, персистентность после рестарта, **BIP320 AsicBoost** и legacy Stratum v1 на реальном контейнере **`uphold/bitcoin-cash-node`** (`-regtest`), а также протокольные тесты диалектов прошивок ASIC, `-race` и `govulncheck`.
> - **Проверка на физическом железе:** железо, прошивки ASIC и окружение у автора и у пользователей скорее всего разные, а сам пул **ещё не обкатывался на физическом ASIC-оборудовании в `mainnet`**. Поэтому перед запуском на постоянку обязательно сначала протестируйте работу у себя (`--demo`, `testnet4`/`chipnet` или 1–2 часа под наблюдением с проверкой `Rejected = 0`, низкого `Stale` и совпадения `1h` хешрейта с веб-панелью майнера). Если возникнут какие-то неполадки — отправляйте их с логами в **GitHub Issues** или исправляйте/адаптируйте под свою конфигурацию с помощью нейросети (PR приветствуются).

Что прописать в веб-интерфейсе майнера (раздел **Pool 1** / **Miner Configuration**):

| Поле в настройках ASIC | Что вводить | Пояснение |
|---|---|---|
| **Pool URL** | `stratum+tcp://<IP_ПУЛА>:3333` | Если пул в домашней сети — локальный IP ПК/Raspberry Pi (например, `192.168.1.50`). Если на VPS — внешний IP сервера. Откройте порт `3333/tcp` в фаерволе (`ufw allow 3333/tcp`). |
| **Worker / User** | `whatsminer-01` (или любое имя) | Имя воркера для статистики (до 64 символов). Выплата всё равно идёт на `PAYOUT_ADDRESS` из настроек пула! |
| **Password** | `x` | Обязательно заполните `x` (многие прошивки не принимают пустой пароль). |

#### Какую начальную сложность (`INITIAL_DIFF`) выбрать?
В пуле работает автоматический **VarDiff** (подстраивает сложность каждые 6 шар под темп ~1 шара в 10 секунд), так что через минуту майнер сам выйдет на оптимальную сложность. Чтобы избежать всплеска шар в первую секунду, задайте стартовую `INITIAL_DIFF` в `.env`:

| Устройство | Примерный хешрейт | Рекомендуемый `INITIAL_DIFF` |
|---|---|---|
| NerdMiner / ESP32 | ~50–300 kH/s | `0.0001` |
| Bitaxe (Ultra / Supra / Gamma) | 0.5–1.5 TH/s | `512` |
| NerdQAxe++ | 4–6 TH/s | `2048` |
| Большой ASIC (WhatsMiner / Antminer S19/S21) | 80–200 TH/s | `16384` |

#### Защита публичного порта Stratum через `ALLOW_CIDRS`
Если пул работает на публичном VPS, укажите в `.env` только ваш белый домашний IP (или подсеть фермы), чтобы отсекать сканеры:
```ini
ALLOW_CIDRS=203.0.113.45/32,192.168.1.0/24
```

---

### 4. Запуск без Docker (отдельный бинарник)

Готовые статические сборки под `linux/amd64`, `linux/arm64` (Raspberry Pi), `darwin/arm64` и `windows/amd64` можно скачать напрямую в [**GitHub Releases**](https://github.com/TiClass322/bch-solo-pool/releases/latest) (либо использовать готовый образ `ghcr.io/ticlass322/bch-solo-pool:latest`), либо собрать из исходников.

1. Убедитесь, что в вашем `bitcoin.conf` на ноде BCHN включены RPC и ZMQ:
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
2. Соберите статический бинарник (`CGO_ENABLED=0`, без C-компилятора):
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
3. Запустите пул:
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

### 5. Настройка уведомлений в Telegram (по желанию)

1. Напишите боту `@BotFather` в Telegram → команда `/newbot` → сохраните токен (`123456:ABC-...`).
2. Зайдите в своего нового бота и нажмите **Start** (`/start`).
3. Узнайте свой числовой `Chat ID` через `@userinfobot`.
4. Пропишите `TELEGRAM_BOT_TOKEN` и `TELEGRAM_CHAT_ID` в `.env` и перезапустите пул. Уведомление о найденном блоке уходит мгновенно; уведомления о лучшей шаре ограничены интервалом 5 минут.

---

### 6. Нагрузочный тест и E2E-проверка

```powershell
# Нагрузочный тест (повышаем антифлуд-лимиты для localhost + включаем pprof):
go run ./cmd/pool --demo --web 127.0.0.1:18080 --diff 1e-7 --max-conns 1000 --submit-rate 5000 --pprof 127.0.0.1:6060
go run ./cmd/loadgen --target 127.0.0.1:3333 --workers 500 --duration 20s --rate-per-worker 2 --markdown

# Статический анализ и тесты с детектором гонок:
go vet ./...
go test -count=1 -v -race ./...
```

Полный E2E-тест на Linux с настоящим контейнером `uphold/bitcoin-cash-node` (`-regtest`):
```bash
bash scripts/regtest_e2e.sh
```

---

### 7. Справочник настроек и частые проблемы (FAQ)

| Переменная `.env` | Флаг CLI | По умолчанию | Описание |
|---|---|---|---|
| `BCH_NETWORK` | `--network` | `mainnet` (`regtest` в `--demo`) | `mainnet` \| `testnet4` \| `chipnet` \| `regtest` |
| `PAYOUT_ADDRESS` | `--payout` | *(обязательно)* | CashAddr или Legacy Base58Check адрес выплаты |
| `STRATUM_LISTEN` | `--stratum` | `0.0.0.0:3333` | Адрес TCP-сервера Stratum v1 |
| `WEB_LISTEN` | `--web` | `127.0.0.1:8080` | Адрес встроенного веб-дашборда и SSE |
| `METRICS_LISTEN` | `--metrics` | `127.0.0.1:9090` | Адрес метрик Prometheus `/metrics` |
| `PPROF_LISTEN` | `--pprof` | *(выключен)* | Изолированный HTTP-сервер профилирования `pprof` |
| `BCHN_RPC_URL` | `--rpc-url` | *(обязательно без `--demo`)* | URL JSON-RPC ноды BCHN |
| `BCHN_RPC_USER` / `PASS` | `--rpc-user` / `--rpc-pass` | *(пусто)* | Логин и пароль RPC ноды BCHN |
| `BCHN_ZMQ_HASHBLOCK` | `--zmq` | *(опционально)* | ZMQ-поток новых блоков (`tcp://host:28332`) |
| `SQLITE_PATH` | `--sqlite` | `./bch-solo-pool.db` | Путь к базе SQLite (режим WAL) |
| `COINBASE_TAG` | `--tag` | `/bch-solo-pool/` | Подпись в `scriptSig` найденного блока (до 32 байт) |
| `INITIAL_DIFF` | `--diff` | `1` | Начальная сложность шар |
| `MAX_CONNS_PER_IP` | `--max-conns` | `16` | Макс. одновременных подключений с одного IP |
| `SUBMIT_RATE_PER_SEC` | `--submit-rate` | `10` | Лимит `mining.submit` в секунду с одного IP |
| `ALLOW_CIDRS` | `--allow-cidrs` | *(пусто = все)* | Белый список подсетей/IP через запятую |
| `TELEGRAM_BOT_TOKEN` / `CHAT_ID` | — | *(опционально)* | Токен бота и ID чата для уведомлений |
| `WEB_PORT` / `METRICS_PORT` | — *(только Compose)* | `8080` / `9090` | Порты на хосте в `deploy/docker-compose.yml` |

#### Частые проблемы
- **На Windows ошибка `access permissions` (`WSAEACCES`) на порту `8080`:** укажите `--web 127.0.0.1:18080` или `WEB_PORT=18080` в `.env`.
- **`BCHN network mismatch` при запуске:** сеть ноды BCHN не совпадает с `BCH_NETWORK` и `PAYOUT_ADDRESS`.
- **`initial getblocktemplate failed ... downloading blocks`:** нода BCHN ещё синхронизируется с сетью (`verificationprogress` в `getblockchaininfo`).
- **`connection rejected by guard`:** добавьте IP фермы в `ALLOW_CIDRS` или увеличьте `MAX_CONNS_PER_IP` / `SUBMIT_RATE_PER_SEC`, если за одним NAT стоит много ASIC.

---

## License / Лицензия

[MIT](LICENSE)
