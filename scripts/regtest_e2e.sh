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

start_pool() {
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
    >>"$TMP_DIR/pool.log" 2>&1 &
  POOL_PID=$!

  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:8080/api/status" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  echo "ERROR: bch-solo-pool failed to start; log output:"
  cat "$TMP_DIR/pool.log"
  return 1
}

stop_pool() {
  if [[ -n "$POOL_PID" ]] && kill -0 "$POOL_PID" 2>/dev/null; then
    kill "$POOL_PID" 2>/dev/null || true
    wait "$POOL_PID" 2>/dev/null || true
  fi
  POOL_PID=""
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

echo "[2/6] Creating regtest wallet, mining 501 blocks (BIP34), and seeding 7 mempool txs..."
bcli createwallet "pooltest" >/dev/null 2>&1 || bcli loadwallet "pooltest" >/dev/null
SEED_ADDR="$(bcli -rpcwallet=pooltest getnewaddress)"
bcli generatetoaddress 501 "$SEED_ADDR" >/dev/null
POOL_ADDR="$(bcli -rpcwallet=pooltest getnewaddress)"
TX_RECV="$(bcli -rpcwallet=pooltest getnewaddress)"
for _ in $(seq 1 7); do
  bcli -rpcwallet=pooltest sendtoaddress "$TX_RECV" 0.1 >/dev/null
done
MEMPOOL_LEN="$(bcli getmempoolinfo | python3 -c 'import json,sys; print(json.load(sys.stdin)["size"])')"
echo "Pool CashAddr payout address: $POOL_ADDR (mempool txs: $MEMPOOL_LEN)"
if (( MEMPOOL_LEN < 7 )); then
  echo "ERROR: expected >= 7 mempool transactions, got $MEMPOOL_LEN"
  exit 1
fi

echo "[3/6] Building bch-solo-pool and miner-sim..."
CGO_ENABLED=0 go build -o "$TMP_DIR/bch-solo-pool" ./cmd/pool
CGO_ENABLED=0 go build -o "$TMP_DIR/miner-sim" ./cmd/miner-sim

echo "[4/6] Starting bch-solo-pool against real BCHN regtest node..."
start_pool

echo "[5/6] Mining block 502 (AsicBoost + 7 txs) and block 503 (Legacy Stratum + 3 txs + restart persistence)..."
if ! timeout 60s "$TMP_DIR/miner-sim" \
  --pool "127.0.0.1:3333" \
  --worker "ci-asicboost" \
  --threads 1 \
  --version-rolling=true \
  --max-blocks 1; then
  echo "ERROR: miner-sim (AsicBoost) failed; pool log:"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

stop_pool
H_AFTER_AB="$(bcli getblockcount)"
LEGACY_BLK_H=$((H_AFTER_AB + 1))
for _ in $(seq 1 3); do
  bcli -rpcwallet=pooltest sendtoaddress "$TX_RECV" 0.1 >/dev/null
done
# Wait >5s so BCHN's internal getblocktemplate cache expires and picks up the new mempool txs.
sleep 6
start_pool

if ! timeout 60s "$TMP_DIR/miner-sim" \
  --pool "127.0.0.1:3333" \
  --worker "ci-legacy" \
  --threads 1 \
  --version-rolling=false \
  --max-blocks 1; then
  echo "ERROR: miner-sim (Legacy Stratum) failed; pool log:"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

echo "[6/6] Verifying CTOR multi-tx blocks (502 & $LEGACY_BLK_H), coinbase payouts, empty mempool, dashboard, and Prometheus..."
HEIGHT="$(bcli getblockcount)"
echo "BCHN regtest block count: $HEIGHT"
if (( HEIGHT < LEGACY_BLK_H )); then
  echo "ERROR: expected height >= $LEGACY_BLK_H, got $HEIGHT"
  cat "$TMP_DIR/pool.log"
  exit 1
fi

POOL_ADDR_NO_PREFIX="${POOL_ADDR#bchreg:}"
for H_MIN in "502:8" "${LEGACY_BLK_H}:4"; do
  BLK_H="${H_MIN%%:*}"
  MIN_TX="${H_MIN##*:}"
  BLK_HASH="$(bcli getblockhash "$BLK_H")"
  BLK_JSON="$(bcli getblock "$BLK_HASH" 2)"
  BLK_JSON="$BLK_JSON" python3 - "$BLK_H" "$MIN_TX" "$POOL_ADDR_NO_PREFIX" <<'PY'
import json, os, sys
height = int(sys.argv[1])
min_tx = int(sys.argv[2])
addr = sys.argv[3]
blk = json.loads(os.environ["BLK_JSON"])
txs = blk.get("tx", [])
if len(txs) < min_tx:
    raise SystemExit(f"block {height}: expected >= {min_tx} txs (CTOR/Merkle), got {len(txs)}")
cb_json = json.dumps(txs[0])
if addr not in cb_json:
    raise SystemExit(f"block {height}: coinbase did not pay to {addr}")
print(f"Verified BCHN block {height}: hash={blk['hash']} txs={len(txs)} coinbase_payout_ok=true")
PY
done

REM_MEMPOOL="$(bcli getmempoolinfo | python3 -c 'import json,sys; print(json.load(sys.stdin)["size"])')"
if (( REM_MEMPOOL != 0 )); then
  echo "ERROR: expected mempool empty after mining blocks 502..$LEGACY_BLK_H, got $REM_MEMPOOL txs"
  exit 1
fi

STATUS_JSON="$(curl -fsS http://127.0.0.1:8080/api/status)"
echo "Dashboard /api/status: $STATUS_JSON"
STATUS_JSON="$STATUS_JSON" python3 - <<'PY'
import json, os
st = json.loads(os.environ["STATUS_JSON"])
if st.get("blocks_found", 0) < 2:
    raise SystemExit(f"expected blocks_found >= 2 across restart in /api/status, got {st.get('blocks_found')}")
print(f"Verified SQLite restart persistence: blocks_found={st['blocks_found']} total_accepted={st['total_accepted']}")
PY
METRICS_OUT="$(curl -fsS http://127.0.0.1:9090/metrics)"
if ! grep -Eq "^bchpool_blocks_found_total [1-9]" <<<"$METRICS_OUT"; then
  echo "ERROR: expected non-zero bchpool_blocks_found_total in /metrics"
  exit 1
fi

echo "SUCCESS: Real BCHN regtest node validated multi-tx CTOR blocks via both AsicBoost and Legacy Stratum v1!"
