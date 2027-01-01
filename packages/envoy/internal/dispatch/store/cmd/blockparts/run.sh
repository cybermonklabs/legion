#!/usr/bin/env bash
# What fills the blocks of a cold migration: the plain count, the count of each file, and the count
# of each statement of the baseline, on one PostgreSQL server.
set -euo pipefail
url=${1:-$LEGION_TEST_PG_DSN}
out=${2:-/work/out/blockparts}
root=$(git rev-parse --show-toplevel)
mkdir -p "$out"/{files,statements,both}
cd "$root/packages/envoy"
go build -o "$out/bin/" ./internal/dispatch/store/cmd/coldmigration ./internal/dispatch/store/cmd/blockparts
psql() { command psql "$url" -XAt "$@"; }
if command -v psql >/dev/null; then
  psql -c "select version()" -c "select name || '=' || setting from pg_settings where name in ('shared_buffers', 'autovacuum', 'jit', 'shared_preload_libraries', 'fsync')"
fi
for n in 1 2 3; do echo "plain $n: $("$out/bin/coldmigration" --database-url "$url" | head -1)"; done
echo "== the count of each file, the baseline sent as one text"
"$out/bin/blockparts" --database-url "$url" --out "$out/files" --statements=false
echo "== the baseline sent statement by statement, no reading between the files"
"$out/bin/blockparts" --database-url "$url" --out "$out/statements" --files=false
echo "== both in one migration"
"$out/bin/blockparts" --database-url "$url" --out "$out/both"
echo "plain 4: $("$out/bin/coldmigration" --database-url "$url" | head -1)"
rm -r "$out/bin"
for f in files/files.csv statements/kinds.csv statements/statements.csv both/files.csv both/kinds.csv; do
  echo "@@ $f"
  cat "$out/$f"
done
echo "@@ end"
