#!/usr/bin/env bash
set -euo pipefail

scale=${1:?usage: inbox-speed-job.sh <0.001|1> [runs]}
runs=${2:-1}
case "$scale" in 0.001 | 1) ;; *)
  echo "inbox-speed-job.sh: the scale is 0.001 or 1, not $scale" >&2
  exit 2
  ;;
esac
admin=${INBOX_SPEED_ADMIN_URL:?INBOX_SPEED_ADMIN_URL must name a superuser login on a PostgreSQL at 127.0.0.1}
: "${PGPASSWORD:?PGPASSWORD is the password the role legion_test gets}"
reader=inbox-reader@example.com
root=$(git rev-parse --show-toplevel)
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$root/packages/envoy/scripts/lib/pg-url.sh"

sql() { pg_url_run "$admin" psql -v ON_ERROR_STOP=1 -qAtc "$1"; }
port=$(sql "select inet_server_port()")

if [ -z "$(sql "select 1 from pg_roles where rolname = 'legion_test'")" ]; then
  printf "create role legion_test login superuser password '%s'\n" "$PGPASSWORD" |
    pg_url_run "$admin" psql -v ON_ERROR_STOP=1 -qAt
fi
seed_url="postgres://legion_test@127.0.0.1:$port/inbox_seed?sslmode=disable"
if [ -z "$(sql "select 1 from pg_database where datname = 'inbox_seed'")" ]; then
  sql "create database inbox_seed owner legion_test"
  started=$(date +%s)
  if [ -n "${INBOX_SEED_DUMP:-}" ]; then
    pg_restore --jobs=6 --no-owner --role=legion_test --dbname="$seed_url" "$INBOX_SEED_DUMP"
    psql "$seed_url" -v ON_ERROR_STOP=1 -qc "analyze"
    echo "inbox-speed-job: restored the seed from $INBOX_SEED_DUMP and analyzed it in $(($(date +%s) - started)) s"
    started=$(date +%s)
    status=0
    (cd "$root/packages/envoy" && DATABASE_URL="$seed_url" go run ./cmd/dispatch project-owner \
      INBOX-SPEED-NO-PROJECT nobody@example.com) || status=$?
    if [ "$status" -ne 2 ]; then
      echo "inbox-speed-job: migrating the restored seed exited $status, not 2 (no such project)" >&2
      exit 1
    fi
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

for run in $(seq 1 "$runs"); do
  sql "drop database if exists dispatch_press_trace"
  started=$(date +%s)
  sql "create database dispatch_press_trace owner legion_test template inbox_seed strategy file_copy"
  echo "inbox-speed-job: run $run cloned the seed in $(($(date +%s) - started)) s"
  started=$(date +%s)
  status=0
  (cd "$root/packages/envoy" &&
    DISPATCH_EXPERT_PRESS_DATABASE_URL="postgres://legion_test@127.0.0.1:$port/dispatch_press_trace?sslmode=disable" \
    DISPATCH_EXPERT_PRESS_SCALE="$scale" \
    go test -v -count=1 -timeout 6h -run '^TestMeInboxNoSlowerOnSeededCorpus$' ./internal/dispatch/api) || status=$?
  echo "inbox-speed-job: run $run's test exited $status in $(($(date +%s) - started)) s"
  sql "drop database dispatch_press_trace"
  [ "$status" -eq 0 ] || exit "$status"
done
