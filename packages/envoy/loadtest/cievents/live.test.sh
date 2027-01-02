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
CREATE TABLE applied_deliveries (delivery_id text, effect text, applied_at timestamptz);
CREATE TABLE ci_event_held (delivery_id text, effect text);
CREATE TABLE ci_event_parked (delivery text);
INSERT INTO applied_deliveries VALUES ('00000000-0000-4000-8000-000000000001', 'ci_workflow_job', '2026-12-31T00:00:05Z');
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
printf '00000000-0000-4000-8000-000000000001\t2026-12-31T00:00:01Z\n' >"$tmp/home/x/quiet-sent.tsv"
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

repo_root=$(cd -- "$here/../../../.." && pwd)
# shellcheck source=bazel/sh/load-function.sh
source "$repo_root/bazel/sh/load-function.sh"
load_function "$here/load.sh" sample
load_function "$here/load.sh" read_waits
unset -f live_snapshot
tree=$tmp/tree
mkdir -p "$tree/packages/envoy/loadtest/cievents" "$tree/packages/envoy/scripts/lib" "$tree/scripts/e2e/lib"
cp "$here/load.sh" "$here/live.sh" "$tree/packages/envoy/loadtest/cievents/"
cp "$here/../../scripts/lib/pg-url.sh" "$tree/packages/envoy/scripts/lib/"
: >"$tree/scripts/e2e/lib/nats-server.sh"
tree_files() { (cd "$tree" && find . -printf '%y %m %p\n' | LC_ALL=C sort && find . -type f -exec sha256sum {} + | LC_ALL=C sort -k2); }
cat >"$tmp/source-load.sh" <<'SH'
trap 'declare -f live_snapshot >"$LIVE_SNAPSHOT_FILE" || true; printf "%s\n" "${USAGE-}" >"$LOAD_USAGE_FILE"' EXIT
source "$@"
SH
mkdir "$tmp/run"
tree_files >"$tmp/tree-before"
load_rc=0
(cd "$tmp/run" && HOME=$tmp/run/home TMPDIR=$tmp/run/tmp OUT=$tmp/run/out DATA=$tmp/run/data \
  LIVE_SNAPSHOT_FILE=$tmp/live_snapshot.sh LOAD_USAGE_FILE=$tmp/load-usage \
  bash "$tmp/source-load.sh" "$tree/packages/envoy/loadtest/cievents/load.sh" --not-an-option) \
  >"$tmp/load-out" 2>"$tmp/load-said" || load_rc=$?
tree_changed=$(tree_files | diff "$tmp/tree-before" - | sed -n 's/^[<>] //p' | tr '\n' ' ') || true
if [ ! -e "$tmp/load-usage" ]; then
  fail "load.sh replaced the test's EXIT trap, so it gave the test no usage line and no live_snapshot (it set its own trap before it refused --not-an-option, or it did not refuse it): it exited $load_rc and said [$(tr '\n' ' ' <"$tmp/load-said")]"
else
  usage=$(<"$tmp/load-usage")
  if [ -z "$usage" ]; then
    fail "load.sh has no USAGE, the usage line this test reads from it: it exited $load_rc and said [$(tr '\n' ' ' <"$tmp/load-said")]"
  else
    [[ $load_rc == 2 && ! -s $tmp/load-out && $(<"$tmp/load-said") == "$usage" && -z $(find "$tmp/run" -mindepth 1 -print -quit) && -z $tree_changed ]] ||
      fail "load.sh did more than read its arguments: it exited $load_rc, printed [$(tr '\n' ' ' <"$tmp/load-out")], said [$(tr '\n' ' ' <"$tmp/load-said")], left [$(find "$tmp/run" -mindepth 1 -printf '%P ')] and changed [$tree_changed] in its tree, want exit 2, its usage line [$usage] and nothing else"
  fi
  if [ -s "$tmp/live_snapshot.sh" ]; then
    # shellcheck source=/dev/null
    source "$tmp/live_snapshot.sh"
  fi
  declare -F live_snapshot >/dev/null || fail "load.sh defines no live_snapshot before it reads its arguments, so its sample has none"
fi
# shellcheck disable=SC2034 # read by load.sh's sample
DISPATCH_URL=http://dispatch.invalid DATABASE=$url
# load.sh's sample writes the metrics to the file its -o names.
curl() {
  local out=
  while [ "$#" -gt 0 ]; do
    if [ "$1" = -o ]; then out=$2; shift; fi
    shift
  done
  if [ -n "$out" ]; then printf 'dispatch_metric 1\n' >"$out"; else printf 'dispatch_metric 1\n'; fi
}
nats() {
  case "$1 $2" in
    "consumer info") printf '{"num_pending":0}\n' ;;
    "stream info") printf '{"state":{"messages":0,"bytes":0,"first_seq":0,"last_seq":0,"consumer_count":1}}\n' ;;
    *) return 1 ;;
  esac
}

mkdir -p "$tmp/sample"
cd "$tmp/sample"
n=0
for data in "$tilde/x" "$tmp/sample/plain"; do
  n=$((n + 1))
  # shellcheck disable=SC2034 # read by load.sh's sample
  OUT=$tmp/out.$n DATA=$data
  mkdir -p -- "$OUT" "$data"
  for ((i = 1; i <= 3; i++)); do
    printf '{"guid":"00000000-0000-4000-8000-%012d","event":"workflow_job","status":202,"time":"2026-12-31T00:00:0%dZ"}\n' "$i" "$i"
  done >"$OUT/live-sent.jsonl"
  rc=0
  HOME=$tmp/home sample live >"$tmp/said" 2>&1 || rc=$?
  got=$(jq -c '.live | {count, pending}' "$OUT/samples.jsonl" 2>/dev/null) || got=""
  if [[ $rc == 0 && $got == '{"count":3,"pending":2}' ]]; then
    printf "PASS: load.sh's sample with DATA=%s reads the 3 sends it wrote to its live.tsv, 2 of them pending\n" "$data"
  else
    fail "load.sh's sample with DATA=$data answered $rc and read [${got:-nothing}], want {\"count\":3,\"pending\":2}, the sends it wrote to $data/live.tsv: $(tr '\n' ' ' <"$tmp/said")"
  fi
done

unknown() { printf 'UNKNOWN: %s\n' "$*" >&2; return 2; }
mkdir -p "$tmp/waits"
cd "$tmp/waits"
for data in "$tilde/x" "$tmp/waits/plain"; do
  n=$((n + 1))
  # shellcheck disable=SC2034 # read by load.sh's read_waits
  OUT=$tmp/out.$n DATA=$data
  mkdir -p -- "$OUT" "$data"
  for ((i = 1; i <= 3; i++)); do
    printf '{"guid":"00000000-0000-4000-8000-%012d","event":"workflow_job","status":202,"time":"2026-12-31T00:00:0%dZ"}\n' "$i" "$i"
  done >"$OUT/quiet-sent.jsonl"
  rc=0
  HOME=$tmp/home read_waits quiet >"$tmp/said" 2>&1 || rc=$?
  got=$(jq -c '{phase, events, not_applied, most_seconds_4: (.most_seconds == 4)}' "$OUT/quiet-waits.json" 2>/dev/null) || got=""
  if [[ $rc == 0 && $got == '{"phase":"quiet","events":3,"not_applied":2,"most_seconds_4":true}' ]]; then
    printf "PASS: load.sh's read_waits with DATA=%s reads the 3 sends it wrote to its quiet-sent.tsv, 2 of them not applied\n" "$data"
  else
    fail "load.sh's read_waits with DATA=$data answered $rc and read [${got:-nothing}], want {\"phase\":\"quiet\",\"events\":3,\"not_applied\":2,\"most_seconds_4\":true}, the sends it wrote to $data/quiet-sent.tsv, and not the 1 send of \$HOME/x/quiet-sent.tsv: $(tr '\n' ' ' <"$tmp/said")"
  fi
done
((failures == 0)) || { printf '%d checks failed\n' "$failures" >&2; exit 1; }
