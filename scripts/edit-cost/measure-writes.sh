#!/usr/bin/env bash
# measure-writes.sh: times single inserts and edits (single-writes.py beside this file) on main, on our tree without one
# migration, and on our tree with it, in turns, on one machine and one PostgreSQL 18.7 of its own. It builds nothing and
# changes no file of either tree.
#
# In a legion-remote-test --script run, ours is the tree at --ref and main is the one at --second-ref.
#
# usage: measure-writes.sh [variable=value]...     the variables below; that run passes arguments and no environment
#
# MEASURE_OURS, MEASURE_MAIN   the two trees, where they are others
# MEASURE_WITHOUT              the migration of ours that is measured, by its name without .up.sql
# MEASURE_PG_BIN               the bin/ of a PostgreSQL 18.7; unset, the archive that bazel/postgres pins
# MEASURE_ROUNDS               rounds (default 3); each round runs all three, each time in another order
# MEASURE_RUNS, MEASURE_WARMUP writes of each kind that one round times (default 20), and the ones before them (default 12)
set -euo pipefail
for setting in "$@"; do
  [[ $setting =~ ^MEASURE_[A-Z_]+= ]] || { echo "measure-writes.sh: $setting is no MEASURE_ variable=value" >&2; exit 64; }
  export "${setting?}"
done

here=$(cd "$(dirname "$0")" && pwd)
export MEASURE_OURS=${MEASURE_OURS:-${GITHUB_WORKSPACE:-$PWD}}
export MEASURE_MAIN=${MEASURE_MAIN:-${RT_SECOND_ROOT:?measure-writes.sh: neither MEASURE_MAIN nor RT_SECOND_ROOT names the tree of main}}

work=$(mktemp -d)
server=""
stop_server() {
  [ -n "$server" ] || return 0
  kill -INT "$server" 2>/dev/null || true
  wait "$server" 2>/dev/null || true
  server=""
}
trap 'stop_server; rm -rf "$work"' EXIT
say() { printf 'measure-writes: %s %s\n' "$(date -u +%H:%M:%S)" "$*"; }

pins=$MEASURE_OURS/bazel/postgres/extensions.bzl
pinned() { # pinned <field>: a value of the x86_64 archives
  sed -n '/^    "x86_64": struct(/,/^    ),/p' "$pins" | sed -nE "s/^ +$1 = \"(.*)\",$/\1/p"
}
fetch() { # fetch <url> <sha256> <file>
  curl -fsSL --retry 5 --retry-all-errors -o "$3" "$1"
  echo "$2  $3" | sha256sum -c --quiet
}
if [ -n "${MEASURE_PG_BIN:-}" ]; then
  bin=$MEASURE_PG_BIN
else
  pg=$work/pg
  mkdir -p "$pg" "$work/deb"
  fetch https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz \
    "$(pinned postgresql_sha256)" "$work/pg.tar.gz"
  tar -xzf "$work/pg.tar.gz" -C "$pg" --strip-components=1
  pool=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p
  glibc=https://archive.ubuntu.com/ubuntu/pool
  fetch "$pool/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb" "$(pinned pgvector_sha256)" "$work/vector.deb"
  fetch "$pool/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb" "$(pinned pg_textsearch_sha256)" "$work/textsearch.deb"
  fetch "$glibc/universe/g/glibc/locales-all_2.39-0ubuntu8_amd64.deb" "$(pinned locales_sha256)" "$work/locales.deb"
  fetch "$glibc/main/g/glibc/libc-bin_2.39-0ubuntu8_amd64.deb" "$(pinned libc_bin_sha256)" "$work/libc-bin.deb"
  for deb in vector textsearch locales libc-bin; do dpkg-deb -x "$work/$deb.deb" "$work/deb"; done
  cp -a "$work/deb/usr/lib/postgresql/18/lib/." "$pg/lib/"
  cp -a "$work/deb/usr/share/postgresql/18/extension/." "$pg/share/extension/"
  export LOCPATH=$work/deb/usr/lib/locale
  for name in C en_US; do
    for alias in UTF-8 UTF8; do cp -a "$LOCPATH/$name.utf8" "$LOCPATH/$name.$alias"; done
  done
  bin=$pg/bin
fi
"$bin/postgres" --version

port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
export TZ=UTC PGPASSWORD=ci MEASURE_URL="postgres://%s:ci@127.0.0.1:$port/%s"
echo ci >"$work/password"
"$bin/initdb" -D "$work/data" -U postgres --pwfile="$work/password" --auth-local=trust --auth-host=scram-sha-256 \
  -c scram_iterations=1 -E UTF8 --locale="${MEASURE_LOCALE:-en_US.utf8}" --no-sync --no-instructions >"$work/initdb.log" 2>&1 ||
  { cat "$work/initdb.log"; exit 1; }
# The settings of bazel/postgres/pg_server.sh, with autovacuum off.
"$bin/postgres" -D "$work/data" -p "$port" -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1255 -c max_prepared_transactions=10 \
  -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off -c autovacuum=off >>"$work/postgres.log" 2>&1 &
server=$!
for _ in $(seq 100); do
  psql -X -h 127.0.0.1 -p "$port" -U postgres -d postgres -Atc 'select 1' >/dev/null 2>&1 && break
  sleep 0.3
done
admin() { psql -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$port" -U postgres -d template1 -Atq "$@"; }
admin <<'SQL' || { tail -n 30 "$work/postgres.log"; exit 1; }
create extension vector;
create extension pg_textsearch;
create role measured login createdb createrole password 'ci';
grant pg_monitor to measured;
SQL
admin -c "select 'server ' || current_setting('server_version') || ', fsync ' || current_setting('fsync') || ', autovacuum ' || current_setting('autovacuum')
  || ', jit ' || current_setting('jit') || ', shared_buffers ' || current_setting('shared_buffers') || ', locale ' || datcollate from pg_database where datname = 'template1'"
say "$(nproc) CPUs, load $(cut -d' ' -f1-3 /proc/loadavg), $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2)"
python3 "$here/single-writes.py"
