CREATE TABLE IF NOT EXISTS blocks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    height INTEGER NOT NULL,
    hash TEXT NOT NULL UNIQUE,
    reward_satoshis INTEGER NOT NULL,
    worker TEXT NOT NULL,
    difficulty REAL NOT NULL,
    status TEXT NOT NULL DEFAULT 'submitted',
    found_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_blocks_found_at ON blocks(found_at DESC);

CREATE TABLE IF NOT EXISTS workers (
    name TEXT PRIMARY KEY,
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL,
    best_share REAL NOT NULL DEFAULT 0,
    total_accepted INTEGER NOT NULL DEFAULT 0,
    total_rejected INTEGER NOT NULL DEFAULT 0,
    total_stale INTEGER NOT NULL DEFAULT 0,
    total_dup INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS hashrate_buckets (
    bucket_ts INTEGER PRIMARY KEY,
    diff_sum REAL NOT NULL DEFAULT 0,
    shares_accepted INTEGER NOT NULL DEFAULT 0,
    shares_rejected INTEGER NOT NULL DEFAULT 0,
    shares_stale INTEGER NOT NULL DEFAULT 0,
    shares_dup INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS kv_state (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
