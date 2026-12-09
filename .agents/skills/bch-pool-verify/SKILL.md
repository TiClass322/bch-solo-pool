---
name: bch-pool-verify
description: >-
  Use when verifying, smoke-testing, or load-benchmarking bch-solo-pool on Windows
  (PowerShell 5.1), or before committing/releasing changes to this repository.
---

# BCH Solo Pool Verification & Benchmark Runbook

## 1. Full Static Analysis, Race Tests & Pure-Go Cross-Compile
Run in Windows PowerShell 5.1 from `d:\Assic`:

```powershell
go vet ./...; if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
go test -count=1 -v -race ./...; if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
$env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="amd64"; go build -trimpath -ldflags="-s -w" ./...
$env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="arm64"; go build -trimpath -ldflags="-s -w" ./...
```

## 2. Enforce LF Line Endings on CI Shell Scripts
Before committing edits to `scripts/*.sh`, verify zero `\r` bytes:

```powershell
$p = 'd:\Assic\scripts\regtest_e2e.sh'
$t = [System.IO.File]::ReadAllText($p).Replace("`r`n", "`n")
[System.IO.File]::WriteAllText($p, $t, (New-Object System.Text.UTF8Encoding($false)))
if ([System.IO.File]::ReadAllText($p).Contains("`r")) { throw 'CRLF found' }
```

## 3. Local Demo & Live HTTP Smoke Check (Windows Port 8080 Workaround)
Port `8080` is reserved by Windows Hyper-V/WinNAT on this host (`WSAEACCES`), so always bind `--web` to `127.0.0.1:18080` locally. Always build temporary smoke binaries and SQLite DBs in `$env:TEMP` and set `$ProgressPreference = 'SilentlyContinue'` before `Invoke-WebRequest`:

```powershell
$ProgressPreference = 'SilentlyContinue'
$exe = Join-Path $env:TEMP 'bchpool-smoke.exe'
$db  = Join-Path $env:TEMP 'bchpool-smoke.db'
go build -o $exe ./cmd/pool
$p = Start-Process -FilePath $exe -ArgumentList '--demo','--stratum','127.0.0.1:13333','--web','127.0.0.1:18080','--metrics','127.0.0.1:19090','--sqlite',$db -PassThru -WindowStyle Hidden
try {
  Start-Sleep -Seconds 2
  (Invoke-WebRequest -UseBasicParsing 'http://127.0.0.1:18080/').StatusCode
  (Invoke-WebRequest -UseBasicParsing 'http://127.0.0.1:18080/api/status').StatusCode
  (Invoke-WebRequest -UseBasicParsing 'http://127.0.0.1:19090/metrics').StatusCode
} finally {
  if ($p -and !$p.HasExited) { Stop-Process -Id $p.Id -Force }
  Remove-Item $exe,$db,($db+'-wal'),($db+'-shm') -ErrorAction SilentlyContinue
}
```

## 4. Localhost Load Benchmark (`cmd/loadgen`)
Default `--demo` difficulty (`5e-5`) and default `Guard` limits (`max-conns=16`, `submit-rate=10`) will ban `127.0.0.1` under localhost load tests. Always override `--diff 1e-7 --max-conns 1000 --submit-rate 5000`:

```powershell
# Pool
go run ./cmd/pool --demo --web 127.0.0.1:18080 --diff 1e-7 --max-conns 1000 --submit-rate 5000 --pprof 127.0.0.1:6060
# Loadgen
go run ./cmd/loadgen --target 127.0.0.1:3333 --workers 100 --duration 10s --rate-per-worker 2 --markdown
```

## 5. Final Hygiene Check
Confirm `git status -s` contains zero `.exe`, `.db`, `.db-wal`, `.db-shm`, or `.env` files.
