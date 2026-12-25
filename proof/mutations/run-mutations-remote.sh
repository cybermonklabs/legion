#!/usr/bin/env bash
set -euo pipefail

out=${1:?usage: run-mutations-remote.sh <absolute evidence directory> [control args...]}
shift
root=${RT_ROOT:-$PWD}
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)

work=$(mktemp -d "$out/work.XXXXXX")
pg_bin=""
pg_started=0
cleanup() {
  local status=$?
  trap - EXIT INT TERM
  if ((pg_started)) && [[ -f "$work/pgdata/postmaster.pid" ]]; then
    "$pg_bin/pg_ctl" -D "$work/pgdata" -m fast -w -t 60 stop || true
  fi
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

unset LEGION_DEADLINE_END TEST_TIMEOUT TEST_TARGET TEST_WORKSPACE TEST_SRCDIR
unset RUNFILES_DIR RUNFILES_MANIFEST_FILE LEGION_TEST_CHECKOUT
unset ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY GOFLAGS GOWORK
unset DISPATCH_TEST_DATABASE_URL DISPATCH_MIGRATION_LOCKS_DATABASE_URL
unset DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET
unset LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL LEGION_E2E_PG_DSN
unset PGHOST PGHOSTADDR PGPORT PGDATABASE PGUSER PGPASSWORD PGSERVICE PGSERVICEFILE PGOPTIONS
export TMPDIR="$work/tmp" TZ=UTC
mkdir -p -- "$TMPDIR" "$work/server" "$work/socket"

archive="$work/postgresql.tar.gz"
archive_url="https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz"
archive_sha256="53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4"
curl --fail --location --max-time 180 --output "$archive" "$archive_url"
printf '%s  %s\n' "$archive_sha256" "$archive" | sha256sum --check -
tar -xzf "$archive" -C "$work/server" --strip-components=1

install_extension() {
  local name=$1 package=$2 url=$3 sha256=$4
  local archive="$work/$name.deb" extracted="$work/$name"
  curl --fail --location --max-time 180 --output "$archive" "$url"
  printf '%s  %s\n' "$sha256" "$archive" | sha256sum --check -
  printf '%s  %s\n' "$sha256" "$url" >> "$out/postgres-inputs.sha256"
  dpkg-deb --extract "$archive" "$extracted"
  cp -a -- "$extracted/usr/lib/postgresql/18/lib/." "$work/server/lib/"
  cp -a -- "$extracted/usr/share/postgresql/18/extension/." "$work/server/share/extension/"
  mkdir -p -- "$work/server/share/licenses/$name"
  cp -a -- "$extracted/usr/share/doc/$package/." "$work/server/share/licenses/$name/"
}

printf '%s  %s\n' "$archive_sha256" "$archive_url" > "$out/postgres-inputs.sha256"
install_extension pgvector postgresql-18-pgvector \
  "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb" \
  "6ea44b99e9fec7453638ea598f4cc9adc228f3de250700a523a9c716326f5a03"
install_extension pg_textsearch postgresql-18-pg-textsearch \
  "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb" \
  "5889340d153f7454e773725d187f196cd8d2914c51e0cee9fba518e9ab83ba33"

for required in bin/initdb bin/postgres bin/pg_config lib/btree_gin.so \
  lib/vector.so share/extension/vector.control share/extension/vector--0.8.7.sql \
  share/licenses/pgvector/copyright lib/pg_textsearch.so \
  share/extension/pg_textsearch.control share/extension/pg_textsearch--1.5.1.sql \
  share/licenses/pg_textsearch/copyright; do
  if [[ ! -r "$work/server/$required" ]]; then
    printf 'PostgreSQL setup: merged tree is missing %s\n' "$required" >&2
    exit 1
  fi
done
pg_bin="$work/server/bin"
"$pg_bin/initdb" -D "$work/pgdata" -U postgres --auth=trust --no-sync \
  --encoding=UTF8 --locale=C --no-instructions \
  -c scram_iterations=1 -c dynamic_shared_memory_type=mmap
pg_started=1
"$pg_bin/pg_ctl" -D "$work/pgdata" -l "$out/postgres-server.log" -w -t 60 \
  -o "-c listen_addresses='' -c unix_socket_directories='$work/socket' \
    -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
    -c max_connections=1255 -c max_prepared_transactions=10 \
    -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off \
    -c backtrace_functions=ResourceOwnerEnlarge -c log_error_verbosity=verbose" start
socket=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$work/socket")
export DISPATCH_TEST_DATABASE_URL="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
"$pg_bin/psql" --no-psqlrc --dbname="$DISPATCH_TEST_DATABASE_URL" --set=ON_ERROR_STOP=1 --tuples-only --no-align --command='select version();' > "$out/postgres-version.log"
cat "$out/postgres-version.log"
"$pg_bin/psql" --no-psqlrc --dbname="$DISPATCH_TEST_DATABASE_URL" --set=ON_ERROR_STOP=1 \
  --tuples-only --no-align > "$out/postgres-extensions.log" <<'SQL'
BEGIN;
CREATE EXTENSION vector VERSION '0.8.7';
CREATE EXTENSION pg_textsearch VERSION '1.5.1';
SELECT extname, extversion FROM pg_extension
WHERE extname IN ('vector', 'pg_textsearch') ORDER BY extname;
ROLLBACK;
SQL
cat "$out/postgres-extensions.log"
"$pg_bin/psql" --no-psqlrc --dbname="$DISPATCH_TEST_DATABASE_URL" --set=ON_ERROR_STOP=1 \
  --tuples-only --no-align --command="
    SELECT name, setting FROM pg_settings
    WHERE name IN ('server_version', 'listen_addresses', 'port', 'unix_socket_directories',
      'fsync', 'full_page_writes', 'synchronous_commit', 'max_connections',
      'max_prepared_transactions', 'shared_preload_libraries', 'pg_textsearch.compress_segments',
      'backtrace_functions', 'log_error_verbosity', 'dynamic_shared_memory_type',
      'scram_iterations', 'jit', 'server_encoding', 'lc_collate', 'lc_ctype', 'TimeZone')
    ORDER BY name;" > "$out/postgres-settings.log"
cat "$out/postgres-settings.log"

python3 "$root/proof/mutations/run-controls.py" --workspace "$root" --output "$out/results" "$@"
