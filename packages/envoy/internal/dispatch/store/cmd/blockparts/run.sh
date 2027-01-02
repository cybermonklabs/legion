#!/usr/bin/env bash
# Where the blocks and the seconds of a cold migration go, on one PostgreSQL server.
# run.sh empty: what a file that does nothing costs. run.sh parts: each step and each statement.
# run.sh both: the same as parts, for this tree (a) and for the tree at RT_SECOND_ROOT (b), in turn on one machine.
set -euo pipefail
what=$1
url=${2:-$LEGION_TEST_PG_DSN}
out=$(mktemp -d)
root=$(git rev-parse --show-toplevel)
mkdir -p "$out/csv"
cd "$root/packages/envoy"
go build -o "$out/bin/" ./internal/dispatch/store/cmd/coldmigration ./internal/dispatch/store/cmd/blockparts
if command -v psql >/dev/null; then
  psql "$url" -XAt -c "select version()" -c "select name || '=' || setting from pg_settings where name in ('shared_buffers', 'autovacuum', 'jit', 'shared_preload_libraries', 'fsync', 'full_page_writes', 'synchronous_commit', 'wal_level', 'max_wal_size', 'checkpoint_timeout')"
fi
grep -m1 'model name' /proc/cpuinfo || true
program=$out/bin/blockparts
pass() { label=$1; shift; "$program" --database-url "$url" --out "$out/csv" --label "$label" "$@"; }
plain() { echo "coldmigration $1: $("$out/bin/coldmigration" --database-url "$url" 2>&1 | head -1)"; }
rights=$'-- This comment has the word grant.\nselect 1;\n'
case $what in
  empty)
    plain 1
    for n in 1 2 3 4 5; do
      pass "time-none-$n" --extra 0
      pass "time-empty20-$n" --extra 20
      pass "time-rights20-$n" --extra 20 --text "$rights"
    done
    for n in 1 2 3; do pass "time-empty1000-$n" --extra 1000; done
    for n in 1 2 3; do
      pass "files-none-$n" --extra 0 --files
      pass "files-empty20-$n" --extra 20 --files
      pass "files-rights20-$n" --extra 20 --text "$rights" --files
    done
    pass files-empty1000-1 --extra 1000 --files
    pass statements-empty20-1 --extra 20 --statements
    pass statements-rights20-1 --extra 20 --text "$rights" --statements
    pass statements-empty1000-1 --extra 1000 --statements
    ;;
  parts)
    plain 1
    plain 2
    for n in 1 2 3 4 5; do
      pass "time-$n"
      pass "time-split-$n" --split
    done
    for n in 1 2 3; do pass "files-$n" --files; done
    pass files-split-1 --files --split
    pass statements-split-1 --statements --split
    plain 3
    ;;
  both)
    (cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$out/second/" ./internal/dispatch/store/cmd/blockparts)
    each() {
      program=$out/bin/blockparts pass "a.$1" "${@:2}"
      program=$out/second/blockparts pass "b.$1" "${@:2}"
    }
    each warm-1
    for n in 1 2 3 4 5 6 7; do each "time-$n"; done
    for n in 1 2 3 4 5 6 7; do each "time-split-$n" --split; done
    for n in 1 2 3; do each "files-$n" --files; done
    each files-split-1 --files --split
    each statements-split-1 --statements --split
    ;;
  *) echo "run.sh empty|parts|both" >&2; exit 64 ;;
esac
echo "@@ csv"
tar -C "$out" -czf "$out/csv.tar.gz" csv
sha256sum <"$out/csv.tar.gz"
base64 -w 160 "$out/csv.tar.gz"
echo "@@ end"
rm -r "$out"
