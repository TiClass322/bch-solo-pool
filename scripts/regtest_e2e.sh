#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="deploy/docker-compose.regtest.yml"
TMP_DIR="$(mktemp -d)"
POOL_PID=""

cleanup() {
  if [[ -n "$POOL_PID" ]] && kill -0 "$POOL_PID" 2>/dev/null; then
    kill "$POOL_PID" 2>/dev/null || true
    wait "$POOL_PID" 2>/dev/null || true
  fi
  docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

bcli() {
  docker compose -f "$COMPOSE_FILE" exec -T bchn-regtest \
    bitcoin-cli -regtest -rpcport=18443 -rpcuser=regtest -rpcpassword=regtest "$@"
}

echo "[1/6] Starting Bitcoin Cash Node (regtest)..."
docker compose -f "$COMPOSE_FILE" up -d

for _ in $(seq 1 30); do
  if bcli getblockchaininfo >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
bcli getblockchaininfo >/dev/null

echo "[2/6] Creating regtest wallet and mining 501 blocks (activating BIP34)..."
bcli createwallet "pooltest" >/dev/null 2>&1 || bcli loadwallet "pooltest" >/dev/null
SEED_ADDR="$(bcli -rpcwallet=pooltest getnewaddress)"
bcli generatetoaddress 501 "$SEED_ADDR" >/dev/null
POOL_ADDR="$(bcli -rpcwallet=pooltest getnewaddress)"
echo "Pool CashAddr payout address: $POOL_ADDR"

echo "[3/6] Building bch-solo-pool and miner-sim..."
CGO_ENABLED=0 go build -o "$TMP_DIR/bch-solo-pool" ./cmd/pool
CGO_ENABLED=0 go build -o "$TMP_DIR/miner-sim" ./cmd/miner-sim

echo "[4/6] Starting bch-solo-pool against real BCHN regtest node..."
"$TMP_DIR/bch-solo-pool" \
  --network regtest \
  --payout "$POOL_ADDR" \
  --rpc-url "http://127.0.0.1:18443" \
  --rpc-user regtest \
  --rpc-pass regtest \
  --zmq "tcp://127.0.0.1:28332" \
  --stratum "127.0.0.1:3333" \
  --web "127.0.0.1:8080" \
  --metrics "127.0.0.1:9090" \
  --sqlite "$TMP_DIR/pool.db" \
  --diff 1e-10 \
  >"$TMP_DIR/pool.log" 2>&1 &
POOL_PID=$!

for _ in $(seq 1 30); do
  if curl -fsS "http://127.0.0.1:8080/api/status" >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done
if ! curl -fsS "http://127.0.0.1:8080/api/status" >/dev/null 2>&1; then
  echo "ERROR: bch-solo-pool failed to start; log output:"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

echo "[5/6] Mining 2 real BCH regtest blocks via Stratum v1 + BIP320 AsicBoost..."
if ! timeout 60s "$TMP_DIR/miner-sim" \
  --pool "127.0.0.1:3333" \
  --worker "ci-e2e" \
  --threads 1 \
  --version-rolling=true \
  --max-blocks 2; then
  echo "ERROR: miner-sim failed or timed out; pool log output:"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

echo "[6/6] Verifying BCHN chain state, coinbase payout, dashboard, and Prometheus..."
HEIGHT="$(bcli getblockcount)"
echo "BCHN regtest block count: $HEIGHT"
if (( HEIGHT < 503 )); then
  echo "ERROR: expected height >= 503, got $HEIGHT"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

BEST_HASH="$(bcli getbestblockhash)"
BLOCK_JSON="$(bcli getblock "$BEST_HASH" 2)"
POOL_ADDR_NO_PREFIX="${POOL_ADDR#bchreg:}"
if ! grep -q "$POOL_ADDR_NO_PREFIX" <<<"$BLOCK_JSON"; then
  echo "ERROR: coinbase of block $BEST_HASH did not pay to $POOL_ADDR"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

STATUS_JSON="$(curl -fsS http://127.0.0.1:8080/api/status)"
echo "Dashboard /api/status: $STATUS_JSON"
METRICS_OUT="$(curl -fsS http://127.0.0.1:9090/metrics)"
if ! grep -q "bchpool_blocks_found_total" <<<"$METRICS_OUT"; then
  echo "ERROR: missing bchpool_blocks_found_total in /metrics"
  exit 1
fi

echo "SUCCESS: Real BCHN regtest node accepted blocks mined through bch-solo-pool!"
