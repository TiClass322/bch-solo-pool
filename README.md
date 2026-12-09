# bch-solo-pool

Repository: `github.com/TiClass322/bch-solo-pool`

A lightweight, pure-Go (`CGO_ENABLED=0`), single-binary **Bitcoin Cash (BCH) Solo Mining Pool** (Stratum v1) with BIP320 AsicBoost support, CashAddr/BIP34 consensus primitives, anti-flood guard, SQLite WAL persistence, embedded live SSE dashboard, Prometheus metrics, Telegram alerts, and dual Mock-RPC / BCHN `regtest` verification.

## Architecture Overview

- **Pure-Go, Zero CGO:** Compiles to a single static binary for Windows, Linux, and ARM64 (Raspberry Pi / Umbrel).
- **BCH-Native Consensus:** No SegWit witness commitments, strict BIP34 minimal height encoding (`OP_1`..`OP_16`), CashAddr (P2PKH, P2SH-20, P2SH-32) and Legacy Base58Check payout validation, CTOR Merkle branches, and exact `big.Int` target comparison.
- **Stratum v1 + AsicBoost:** BIP310/BIP320 `mining.configure` (`version-rolling`), `vardiff`, and per-job share deduplication.
- **Observability & Safety:** Per-IP connection caps, Token Bucket rate limiting, slowloris line limits, embedded live SSE UI, `/metrics` for Prometheus, and optional Telegram notifications.

## Roadmap

- [x] **Milestone 1:** Project bootstrap, fail-fast configuration, and BCH consensus primitives (`address`, `coinbase`, `merkle`, `header`)
- [ ] **Milestone 2:** BCHN RPC + ZMQ client, built-in Mock RPC, Stratum v1 server, and `cmd/miner-sim`
- [ ] **Milestone 3:** Anti-flood guard and pure-Go SQLite (WAL) persistence
- [ ] **Milestone 4:** Embedded live SSE dashboard, Prometheus metrics, and Telegram alerts
- [ ] **Milestone 5:** CLI load benchmark (`cmd/loadgen`) and `pprof` profiling
- [ ] **Milestone 6:** Production Docker Compose (pruned BCHN), Umbrel manifest, `regtest` CI, and interview/article docs
