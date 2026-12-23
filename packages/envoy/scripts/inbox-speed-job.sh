#!/usr/bin/env bash
# Compare the Inbox's one read against its predecessors with corpus-measure.
# Run from the repository root. Keep the seed and use a fresh clone for each run.
#
#   packages/envoy/scripts/inbox-speed-job.sh <scale> [runs]
#
# <scale> is 0.001 for iteration or 1 for a full corpus. Use a disposable PostgreSQL server
# at 127.0.0.1. INBOX_SPEED_ADMIN_URL names its superuser login. PGPASSWORD supplies the
# legion_test password; the script creates that role if needed. The script keeps inbox_seed
# for later runs at the same scale. It refuses to replace a database named dispatch_press_trace.
#
# A scale-1 seed takes hours, so a seed can be kept as a pg_dump and restored in its place:
#   INBOX_SEED_DUMP_OUT=<file>  after seeding, write the seed there (pg_dump, custom format)
#   INBOX_SEED_DUMP=<file>      with no inbox_seed yet, restore it from that dump (pg_restore -j 6,
#                               then ANALYZE, then this build's migrations) instead of seeding
# The caller moves the file to and from storage. Restoring a full seed avoids writing it again.
set -euo pipefail

scale=${1:?usage: inbox-speed-job.sh <0.001|1> [runs]}
runs=${2:-1}
case "$scale" in 0.001 | 1) ;; *)
  echo "inbox-speed-job.sh: the scale is 0.001 or 1, not $scale" >&2
  exit 2
  ;;
esac
if [[ ! "$runs" =~ ^[1-9][0-9]*$ ]]; then
  echo "inbox-speed-job.sh: runs must be a positive integer" >&2
  exit 2
fi
admin=${INBOX_SPEED_ADMIN_URL:?INBOX_SPEED_ADMIN_URL must name a superuser login on a PostgreSQL at 127.0.0.1}
: "${PGPASSWORD:?PGPASSWORD is the password the role legion_test gets}"
if [[ -n "${PGSERVICE:-}${PGHOSTADDR:-}" ]]; then
  echo "inbox-speed-job.sh: unset PGSERVICE and PGHOSTADDR before running on the private server" >&2
  exit 2
fi
if [[ ! "$admin" =~ ^postgres(ql)?://[^/@]+@127[.]0[.]0[.]1(:[0-9]+)?/[^/?]+(\?sslmode=disable)?$ ]]; then
  echo "inbox-speed-job.sh: INBOX_SPEED_ADMIN_URL must be a PostgreSQL URL at 127.0.0.1 with no options except sslmode=disable" >&2
  exit 2
fi
reader=inbox-reader@example.com
root=$(git rev-parse --show-toplevel)

psql_admin() { psql -X --dbname="$admin" -v ON_ERROR_STOP=1 -qAt "$@"; }
sql() { psql_admin -c "$1"; }
port=$(sql "select inet_server_port() where inet_server_addr() = '127.0.0.1'::inet
  and current_setting('transaction_read_only') = 'off' and not pg_is_in_recovery()")
if [[ -z "$port" ]]; then
  echo "inbox-speed-job.sh: the admin connection must reach a writable PostgreSQL server at 127.0.0.1" >&2
  exit 2
fi
clone_exists=$(sql "select 1 from pg_database where datname = 'dispatch_press_trace'")
if [[ -n "$clone_exists" ]]; then
  echo "inbox-speed-job.sh: dispatch_press_trace already exists; refusing to replace it" >&2
  exit 2
fi

role_exists=$(sql "select 1 from pg_roles where rolname = 'legion_test'")
if [[ -z "$role_exists" ]]; then
  psql_admin <<'SQL'
\getenv inbox_password PGPASSWORD
create role legion_test login superuser password :'inbox_password';
SQL
fi
seed_url="postgres://legion_test@127.0.0.1:$port/inbox_seed?sslmode=disable"
seed_exists=$(sql "select 1 from pg_database where datname = 'inbox_seed'")
if [[ -z "$seed_exists" ]]; then
  sql "create database inbox_seed owner legion_test"
  started=$(date +%s)
  if [ -n "${INBOX_SEED_DUMP:-}" ]; then
    pg_restore --jobs=6 --no-owner --role=legion_test --dbname="$seed_url" "$INBOX_SEED_DUMP"
    psql -X "$seed_url" -v ON_ERROR_STOP=1 -qc "analyze"
    echo "inbox-speed-job: restored the seed from $INBOX_SEED_DUMP and analyzed it in $(($(date +%s) - started)) s"
    started=$(date +%s)
    (cd "$root/packages/envoy" && go run ./cmd/dispatch-migrate --database-url "$seed_url")
    echo "inbox-speed-job: applied this build's migrations to the restored seed in $(($(date +%s) - started)) s"
  else
    (cd "$root/packages/envoy" && go run ./cmd/dispatch-seed --database-url "$seed_url" \
      --profile expert-press --scale "$scale" --inbox-reader "$reader")
    echo "inbox-speed-job: seeded at scale $scale in $(($(date +%s) - started)) s"
    if [ -n "${INBOX_SEED_DUMP_OUT:-}" ]; then
      started=$(date +%s)
      pg_dump --format=custom --compress=zstd:3 --no-owner --file="$INBOX_SEED_DUMP_OUT" "$seed_url"
      echo "inbox-speed-job: dumped the seed to $INBOX_SEED_DUMP_OUT in $(($(date +%s) - started)) s"
    fi
  fi
fi

clone_url="postgres://legion_test@127.0.0.1:$port/dispatch_press_trace?sslmode=disable"
for ((run = 1; run <= runs; run++)); do
  (
    started=$(date +%s)
    sql "create database dispatch_press_trace owner legion_test template inbox_seed strategy file_copy"
    trap 'sql "drop database dispatch_press_trace"' EXIT
    echo "inbox-speed-job: run $run cloned the seed in $(($(date +%s) - started)) s"
    started=$(date +%s)
    status=0
    (cd "$root" &&
      timeout 6h bazel run //packages/envoy/cmd/corpus-measure -- inbox-speed \
        --database-url "$clone_url" --scale "$scale") || status=$?
    echo "inbox-speed-job: run $run's measurement exited $status in $(($(date +%s) - started)) s"
    exit "$status"
  )
done
