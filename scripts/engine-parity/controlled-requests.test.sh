#!/usr/bin/env bash
set -euo pipefail

tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
build=${1:?a doc-callers.test.sh output directory is required}
: "${ENGINE_PARITY_CALLER_DATABASE_URL:?a disposable test server is required}"
root=$(mktemp -d "${TMPDIR:-/tmp}/controlled-requests.XXXXXX")
database="parity_request_${root##*.}"
mkfifo "$root/refused-port"
python3 - "$root/refused-port" <<'PY' &
import signal
import socket
import sys

with socket.socket() as held:
    held.bind(("127.0.0.1", 0))
    with open(sys.argv[1], "w") as ready:
        ready.write(f"{held.getsockname()[1]}\n")
    signal.pause()
PY
keeper=$!
trap 'kill "$keeper"; wait "$keeper" || true; dropdb --if-exists --force --maintenance-db="$ENGINE_PARITY_CALLER_DATABASE_URL" "$database"; rm -rf "$root"' EXIT
read -r port < "$root/refused-port"
jq -c 'select(.id == "controlled-span:authored")' "$tool/fixtures/doc-callers.jsonl" > "$root/input.jsonl"
unavailable="host=127.0.0.1 port=$port dbname=controlled_test connect_timeout=1"
failed=0
for case in unavailable working; do
  dsn=$ENGINE_PARITY_CALLER_DATABASE_URL
  [ "$case" != unavailable ] || dsn=$unavailable
  status=0
  jq -nc --arg in "$root/input.jsonl" --arg out "$root/$case.jsonl" '{in:$in,out:$out}' |
    env -u DISPATCH_TEST_DATABASE_URL_FROM -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      DISPATCH_TEST_DATABASE_URL="$dsn" ENGINE_PARITY_SERVE=1 \
      "$build/head-ops.test" -test.run '^TestEngineParityControlledDocs$' -test.count=1 \
      > "$root/$case.log" 2>&1 || status=$?
  if [ "$case" = unavailable ]; then
    if [ "$status" != 0 ] && ! grep -q '^engine-parity-done ' "$root/$case.log"; then
      echo "ok controlled request: unavailable database exits $status without acknowledgment"
    else
      echo "FAIL controlled request: unavailable database exits $status but acknowledges failed work" >&2
      failed=1
    fi
  elif [ "$status" = 0 ] && grep -q '^engine-parity-done ' "$root/$case.log" &&
    jq -e '.rebuild_tree.tree and .rebuild_markdown.value and .approval_carry.value' "$root/$case.jsonl" > /dev/null; then
    echo 'ok controlled request: working database answers and acknowledges'
  else
    echo "FAIL controlled request: working database exits $status or gives no final answer" >&2
    cat "$root/$case.log" >&2
    failed=1
  fi
done

template=$(psql -XAt "$ENGINE_PARITY_CALLER_DATABASE_URL" -c "select datname from pg_database where datname like 'dispatch_shared_v1_%' order by oid desc limit 1")
[ -n "$template" ]
createdb --maintenance-db="$ENGINE_PARITY_CALLER_DATABASE_URL" --template="$template" --strategy=file_copy "$database"
read_dsn=$(bun -e 'const url = new URL(process.argv[1]); url.pathname = process.argv[2]; console.log(url.href)' "$ENGINE_PARITY_CALLER_DATABASE_URL" "$database")
psql -Xq -v ON_ERROR_STOP=1 "$read_dsn" -v md="$(jq -r .md "$root/input.jsonl")" <<'SQL'
insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('priority', 'controlled-request', 'priority', 'project', 'live',
  jsonb_build_object('description', :'md'), now(), '{"kind":"system","id":"test"}', 0);
SQL
invoke() {
  env ENGINE_PARITY_DATABASE_URL="$read_dsn" ENGINE_PARITY_CALLER_DATABASE_URL="$1" \
    ENGINE_PARITY_CPU_COMMAND='echo 10' \
    bun "$tool/production.ts" --scratch "$root/scratch" --budget 300 --workers 1 --stage 2 \
      --root "$repo" --browser-root "$repo" \
      --base-test "$build/base.test" --head-test "$build/head.test" \
      --cut-base-test "$build/base-api.test" --cut-head-test "$build/head-api.test" \
      --spec-base-test "$build/base-judge.test" --spec-head-test "$build/head-judge.test" \
      --docs-base-test "$build/base-ops.test" --docs-head-test "$build/head-ops.test" \
      > "$root/driver-$2.out" 2> "$root/driver-$2.err"
}
status=0
ENGINE_PARITY_STOP_AFTER_CHUNKS=0 invoke "" without-controlled || status=$?
if [ "$status" = 3 ] &&
  jq -e '.steps | has("docsBase") or has("docsHead") | not' \
    "$root/scratch/state/checkpoint.json" > /dev/null; then
  echo 'ok controlled identity: disabled callers have no controlled step counters'
else
  echo "FAIL controlled identity: disabled callers exit $status or leave controlled counters" >&2
  cat "$root/driver-without-controlled.err" >&2
  failed=1
fi
status=0
invoke "$ENGINE_PARITY_CALLER_DATABASE_URL" switched || status=$?
if [ "$status" = 2 ] &&
  grep -q 'refuses to resume: the controlled differs from the checkpoint' "$root/driver-switched.err"; then
  echo 'ok controlled identity: enabling callers refuses the disabled checkpoint before starting steps'
else
  echo "FAIL controlled identity: switched callers exit $status or reach a missing step" >&2
  cat "$root/driver-switched.err" >&2
  failed=1
fi
rm -rf "$root/scratch"
status=0
invoke "$unavailable" unavailable || status=$?
if [ "$status" = 1 ] && grep -q 'the docsBase step failed (exit 1)' "$root/driver-unavailable.err" &&
  jq -e '.chunk == 0 and .cursor == 0 and .logs.hashes == 0 and .logs.results == 0' \
    "$root/scratch/state/checkpoint.json" > /dev/null &&
  [ ! -e "$root/scratch/work" ]; then
  echo 'ok controlled chunk: failed worker leaves cursor, results and hashes uncommitted'
else
  echo "FAIL controlled chunk: unavailable caller exits $status or checkpoints failed work" >&2
  cat "$root/driver-unavailable.err" >&2
  failed=1
  rm -rf "$root/scratch"
fi
status=0
invoke "$ENGINE_PARITY_CALLER_DATABASE_URL" working || status=$?
if [ "$status" = 0 ] && grep -q 'chunk 1: priority-description: 1 texts' "$root/driver-working.err" &&
  jq -e '.chunk == 1 and .cursor == 1 and .logs.hashes > 0 and .logs.results > 0 and .processed["priority-description"].texts == 1' \
    "$root/scratch/state/checkpoint.json" > /dev/null &&
  [ ! -e "$root/scratch/work" ]; then
  echo 'ok controlled chunk: working database computes the row and completes'
else
  echo "FAIL controlled chunk: working caller exits $status or does not complete" >&2
  cat "$root/driver-working.err" >&2
  failed=1
fi
exit "$failed"
