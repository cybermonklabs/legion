#!/usr/bin/env bash
# Run Go tests linked with one entry's Lean archive, as packages/daemon/internal/core/lean/README.md says.
# Usage: scratch/testlean.sh <log-name> <archive-module> <run-regex> <package>...
set -u
ws=$(cd "$(dirname "$0")/.." && pwd)
log="$ws/scratch/$1.log"
archive=$2
run=$3
shift 3
export PATH="$HOME/.elan/bin:$PATH" LEAN_NUM_THREADS=3
lean_dir="$ws/scratch/cutover/packages/daemon/internal/core/lean"
prefix=$(cd "$lean_dir" && lean --print-prefix)
export CGO_ENABLED=1 CGO_CFLAGS="-I$prefix/include"
export CGO_LDFLAGS="$lean_dir/.lake/build/lib/$archive.a -L$prefix/lib/lean -L$prefix/lib \
  -Wl,--start-group -lInit -lleanrt -Wl,--end-group -l:libc++.a -l:libc++abi.a -l:libgmp.a -l:libuv.a \
  -lpthread -ldl -lm -lrt"
export GOFLAGS=-p=3 GOMAXPROCS=3
cd "$ws/scratch/cutover/packages/daemon"
start=$(date -u +%FT%TZ)
systemd-run --user --scope -q -p MemoryMax=24G -p MemorySwapMax=0 -p CPUQuota=300% \
  env PATH="$PATH" LEAN_NUM_THREADS=3 CGO_ENABLED=1 CGO_CFLAGS="$CGO_CFLAGS" CGO_LDFLAGS="$CGO_LDFLAGS" \
  GOFLAGS="$GOFLAGS" GOMAXPROCS=3 HOME="$HOME" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" \
  go test -v -tags leancopy -count=1 -run "$run" "$@" >"$log" 2>&1
status=$?
echo "start=$start end=$(date -u +%FT%TZ) exit=$status log=$log"
grep -E "^(ok|FAIL|---|panic)|no test files" "$log" | grep -v "^--- PASS" | head -40
grep -c "^--- PASS\|^    --- PASS" "$log" | sed 's/^/pass-lines=/'
