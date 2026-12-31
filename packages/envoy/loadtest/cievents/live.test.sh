#!/usr/bin/env bash
# If this test fails because it is brittle, delete it.
set -euo pipefail
exec </dev/null

dsn=${LEGION_TEST_PG_DSN:-}
[[ $dsn =~ ^(postgres(ql)?://[^/?]*)(/[^?]*)?(\?.*)?$ ]] || {
  printf 'FAIL: LEGION_TEST_PG_DSN is not a postgres:// URL; run this through its Bazel target, whose postgres service sets it\n' >&2
  exit 1
}
server=${BASH_REMATCH[1]} query=${BASH_REMATCH[4]}
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=packages/envoy/scripts/lib/pg-url.sh
source "$here/../../scripts/lib/pg-url.sh"
# shellcheck source=packages/envoy/loadtest/cievents/live.sh
source "$here/live.sh"

database=live_test_$$
url=$server/$database$query
tmp=$(mktemp -d "${TMPDIR:-/tmp}/live-test.XXXXXX")
admin() { pg_url_run "$dsn" psql -X -qAt -v ON_ERROR_STOP=1 "$@"; }
cleanup() {
  admin -c "drop database if exists $database with (force)" >/dev/null 2>&1 || true
  rm -rf -- "$tmp"
}
trap cleanup EXIT
admin -c "create database $database"
pg_url_run "$url" psql -X -qAt -v ON_ERROR_STOP=1 <<'SQL'
CREATE TABLE applied_deliveries (delivery_id text, effect text);
CREATE TABLE ci_event_held (delivery_id text, effect text);
CREATE TABLE ci_event_parked (delivery text);
INSERT INTO applied_deliveries VALUES ('00000000-0000-4000-8000-000000000001', 'ci_workflow_job');
SQL

rows() {
  local n
  for ((n = 1; n <= $1; n++)); do
    printf '00000000-0000-4000-8000-%012d\tworkflow_job\t2026-12-31T00:00:0%dZ\n' "$n" "$n"
  done
}

failures=0
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  failures=$((failures + 1))
}

mkdir -p "$tmp/home/x" "$tmp/work/~/x" "$tmp/work/it's"
rows 1 >"$tmp/home/x/live.tsv"
rows 3 >"$tmp/work/~/x/live.tsv"
rows 3 >"$tmp/work/it's/live.tsv"
cd "$tmp/work"

tilde='~'
for data in "$tilde/x" "$tmp/work/$tilde/x" "it's"; do
  [ -s "$data/live.tsv" ] || { fail "the test wrote no file $data/live.tsv"; continue; }
  got=$(HOME=$tmp/home live_snapshot "$url" "$data/live.tsv" 2>&1) || {
    fail "live_snapshot with DATA=$data failed: ${got//$'\n'/ }"
    continue
  }
  if [[ $got =~ \"count\"\ :\ ([0-9]+),\ \"pending\"\ :\ ([0-9]+) ]] && [ "${BASH_REMATCH[1]} ${BASH_REMATCH[2]}" = "3 2" ]; then
    printf 'PASS: live_snapshot with DATA=%s reads the 3 rows the script wrote there, 2 of them pending\n' "$data"
  else
    fail "live_snapshot with DATA=$data answered [${got//$'\n'/ }], want count 3 and pending 2: the rows of $data/live.tsv, which the script checked and wrote, and not the 1 row of \$HOME/x/live.tsv"
  fi
done
((failures == 0)) || { printf '%d checks failed\n' "$failures" >&2; exit 1; }
