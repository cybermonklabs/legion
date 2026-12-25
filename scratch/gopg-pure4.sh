#!/usr/bin/env bash
# Run Go tests of the scratch tree of the current cutover (scratch/cut2) on the test Postgres at 127.0.0.1:55432.
# Usage: scratch/gopg-cut2.sh <log-name> <run-regex> <package>...
set -u
ws=$(cd "$(dirname "$0")/.." && pwd)
log="$ws/scratch/$1.log"
run=$2
shift 2
password=$(docker inspect dispatch-pg --format '{{range .Config.Env}}{{println .}}{{end}}' | sed -n 's/^POSTGRES_PASSWORD=//p')
if [ -z "$password" ]; then
  echo "UNKNOWN: no password read for the Postgres at 127.0.0.1:55432" >&2
  exit 2
fi
dsn="postgres://postgres:$password@127.0.0.1:55432/postgres?sslmode=disable"
cd "$ws/scratch/pure4/packages/daemon"
start=$(date -u +%FT%TZ)
systemd-run --user --scope -q -p MemoryMax=24G -p MemorySwapMax=0 -p CPUQuota=300% \
  env PATH="$PATH" HOME="$HOME" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOFLAGS=-p=3 GOMAXPROCS=3 \
  LEGION_TEST_PG_DSN="$dsn" \
  go test -v -count=1 -timeout 40m -run "$run" "$@" >"$log" 2>&1
status=$?
echo "start=$start end=$(date -u +%FT%TZ) exit=$status log=$log"
grep -E "^(ok|FAIL|panic)|^--- FAIL|^    --- FAIL|^--- PASS|^    --- PASS|no test files|no tests to run" "$log" | head -60
