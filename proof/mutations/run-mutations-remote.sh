#!/usr/bin/env bash
# Run mutations/run-controls.py on an isolated PostgreSQL 18.7 server in remote --sh mode.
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
pg_bin="$work/server/bin"
"$pg_bin/initdb" -D "$work/pgdata" -U postgres --auth=trust --no-sync --encoding=UTF8 --locale=C
pg_started=1
"$pg_bin/pg_ctl" -D "$work/pgdata" -l "$out/postgres-server.log" -w -t 60 \
  -o "-c listen_addresses='' -c unix_socket_directories='$work/socket' -c dynamic_shared_memory_type=mmap -c jit=off -c max_connections=200" start
socket=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$work/socket")
export DISPATCH_TEST_DATABASE_URL="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
"$pg_bin/psql" --no-psqlrc --dbname="$DISPATCH_TEST_DATABASE_URL" --set=ON_ERROR_STOP=1 --tuples-only --no-align --command='select version();' > "$out/postgres-version.log"
cat "$out/postgres-version.log"

python3 "$root/proof/mutations/run-controls.py" --workspace "$root" --output "$out/results" "$@"
