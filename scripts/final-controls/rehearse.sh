#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tree=$(cd "$here/../.." && pwd)
out=/work/out/controls
work=$(mktemp -d)
server=
stop() {
  [ -z "$server" ] || { kill -INT "$server" 2>/dev/null || true; wait "$server" 2>/dev/null || true; }
  rm -rf -- "$work"
}
trap stop EXIT
mkdir -p "$out"
# say <text>: into the log, which the runner shows only at its end, and into progress.txt under the run's id, which can be read before.
say() {
  printf 'REHEARSAL %s\n' "$*"
  printf '%s REHEARSAL %s\n' "$(date -u +%H:%M:%S)" "$*" >>"$out/progress.txt"
  [ -z "${RT_STORE:-}" ] || "$RT_STORE" put "$out/progress.txt" progress.txt >/dev/null || true
}
export GOWORK=off CONTROLS_TREE=$tree
python3 "$here/controls.py" check >"$out/check.txt" || true
say "$(tail -n 1 "$out/check.txt")"
python3 "$here/controls.py" list >"$out/controls.tsv"
python3 "$here/controls.py" overlay "$work/overlay" >"$out/overlay.txt"
for package in store api; do
  say "build $package"
  (cd "$tree/packages/envoy" && go test -c -vet=off -overlay "$work/overlay/overlay.json" -o "$work/$package.test" "./internal/dispatch/$package") >"$out/build-$package.log" 2>&1 || {
    tail -n 80 "$out/build-$package.log"
    exit 1
  }
done

say 'fetch PostgreSQL'
pins=$tree/bazel/postgres/extensions.bzl
pin() { sed -n '/^    "x86_64": struct(/,/^    ),/p' "$pins" | sed -nE "s/^ +$1 = \"(.*)\",$/\1/p"; }
fetch() { curl -fsSL --connect-timeout 20 --max-time 300 --retry 5 --retry-all-errors -o "$3" "$1"; echo "$2  $3" | sha256sum -c --quiet; }
pg=$work/postgres
mkdir -p "$pg" "$work/deb"
fetch https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz "$(pin postgresql_sha256)" "$work/postgres.tar.gz"
tar -xzf "$work/postgres.tar.gz" -C "$pg" --strip-components=1
pool=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p
ubuntu=https://archive.ubuntu.com/ubuntu/pool
fetch "$pool/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb" "$(pin pgvector_sha256)" "$work/vector.deb"
fetch "$pool/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb" "$(pin pg_textsearch_sha256)" "$work/textsearch.deb"
fetch "$ubuntu/universe/g/glibc/locales-all_2.39-0ubuntu8_amd64.deb" "$(pin locales_sha256)" "$work/locales.deb"
fetch "$ubuntu/main/g/glibc/libc-bin_2.39-0ubuntu8_amd64.deb" "$(pin libc_bin_sha256)" "$work/libc-bin.deb"
for name in vector textsearch locales libc-bin; do dpkg-deb -x "$work/$name.deb" "$work/deb"; done
cp -a "$work/deb/usr/lib/postgresql/18/lib/." "$pg/lib/"
cp -a "$work/deb/usr/share/postgresql/18/extension/." "$pg/share/extension/"
export LOCPATH=$work/deb/usr/lib/locale TZ=UTC
for name in C en_US; do for suffix in UTF-8 UTF8; do cp -a "$LOCPATH/$name.utf8" "$LOCPATH/$name.$suffix"; done; done
"$pg/bin/postgres" --version | tee "$out/postgres-version.txt"
grep -q 'PostgreSQL) 18\.7$' "$out/postgres-version.txt"

printf 'ci\n' >"$work/password"
"$pg/bin/initdb" -D "$work/data" -U postgres --pwfile="$work/password" --auth-local=trust \
  --auth-host=scram-sha-256 -c scram_iterations=1 -c dynamic_shared_memory_type=mmap \
  -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions >"$out/initdb.log" 2>&1 || { cat "$out/initdb.log"; exit 1; }
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
"$pg/bin/postgres" -D "$work/data" -p "$port" -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1255 \
  -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch \
  -c pg_textsearch.compress_segments=off -c backtrace_functions=ResourceOwnerEnlarge \
  -c log_error_verbosity=verbose >"$out/postgres.log" 2>&1 &
server=$!
for _ in $(seq 100); do
  PGPASSWORD=ci psql -X -h 127.0.0.1 -p "$port" -U postgres -d postgres -Atc 'select 1' >/dev/null 2>&1 && break
  sleep 0.3
done
PGPASSWORD=ci psql -X -h 127.0.0.1 -p "$port" -U postgres -d postgres -Atc 'select 1' >/dev/null || { tail -n 30 "$out/postgres.log"; exit 1; }
server_version=$(PGPASSWORD=ci psql -X -h 127.0.0.1 -p "$port" -U postgres -d postgres -Atc 'show server_version')
[ "$server_version" = 18.7 ] || { printf 'wrong PostgreSQL version: %s\n' "$server_version"; exit 1; }
say "PostgreSQL $server_version at local port $port"

export DISPATCH_TEST_DATABASE_URL="postgres://postgres:ci@127.0.0.1:$port/postgres?sslmode=disable"
unset LEGION_TEST_PG_DSN DISPATCH_TEST_DATABASE_URL_FROM BROKER_TEST_DATABASE_URL_FROM
python3 "$here/rehearse.py" "$tree" "$work" "$out"
