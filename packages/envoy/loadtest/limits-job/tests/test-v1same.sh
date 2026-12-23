#!/usr/bin/env bash
# test-v1same.sh [CASE...]: script tests of c-v1-same's capture (run.sh's v1same_capture with
# v1same_read and v1same_warm, as run.sh defines them) against fake-dispatch.py on 127.0.0.1, in the
# issue pod with no database, and of two such captures compared by v1same_pair.py. The buffer cache
# reading is a stub that records its points. Each case prints PASS or FAIL; the run exits 1 if any
# fails. JOB_DIR (default the parent) points it at a copy of the scripts, which controls.sh breaks.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
TESTS=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/v1same-tests.XXXXXX")
trap 'rm -rf "$WORK"' EXIT
AGENT='Bearer agent-token' PERSON='person@example.invalid'
BUDGETED='b1 b2 b3 b4'

want() { grep -qF -- "$2" <<< "$1" || { echo "MISSING: $2"; return 1; }; }

# capture_env NAME: what run.sh holds when it calls v1same_capture, under $WORK/NAME, with the plan
# (plan/requests.tsv: ordinary reads o1-o9, budgeted reads b1-b4, b1 and b2 one path read with and
# without trees, b4 a person's) and the capture's functions from run.sh.
capture_env() {
  ROOT=$WORK/$1
  P=IR PHASE=v1same-base PHASE_DIR=$ROOT/out LOADTEST_ROOT=$ROOT/lt BIN=$ROOT/bin TMPDIR=$ROOT/tmp V1SAME_PARALLEL=3
  mkdir -p "$ROOT/plan" "$PHASE_DIR" "$LOADTEST_ROOT/pg/log" "$BIN" "$TMPDIR"
  echo 'postgres started' > "$LOADTEST_ROOT/pg/log/postgresql.log"
  printf 'Authorization: %s\n' "$AGENT" > "$LOADTEST_ROOT/agent.headers"
  printf 'X-Dispatch-User: %s\n' "$PERSON" > "$LOADTEST_ROOT/person.headers"
  echo '{"dispatch_commit": "5ac82ddccc719337300987e81f9c31d8ee2b0e5a"}' > "$BIN/envoy-dispatch.json"
  {
    row o1 'GET /api/v1/issues/{key}' 0 PRJA-1 /api/v1/issues/PRJA-1 agent issue
    row o2 'GET /api/v1/issues/{key}' 1 PRJA-1 /api/v1/issues/PRJA-1 agent issue
    row o3 'GET /api/v1/issues/{key}/summary' 0 PRJA-1 /api/v1/issues/PRJA-1/summary agent issue
    row b1 'GET /api/v1/issues/{key}/references' 0 PRJA-1 /api/v1/issues/PRJA-1/references agent issue
    row o4 'GET /api/v1/issues/{key}/subscribers' 0 PRJA-1 /api/v1/issues/PRJA-1/subscribers person issue
    row o5 'GET /api/v1/artifacts/{id}' 0 doc-1 /api/v1/artifacts/doc-1 agent issue
    row b2 'GET /api/v1/issues/{key}/references' 1 PRJA-1 /api/v1/issues/PRJA-1/references agent issue
    row b3 'GET /api/v1/artifacts/{id}/text' 0 doc-1 '/api/v1/artifacts/doc-1/text?as_of=2026-12-01T00:00:00Z' agent issue
    row o6 'GET /api/v1/artifacts/{id}' 1 doc-1 /api/v1/artifacts/doc-1 agent issue
    row o7 'GET /api/v1/issues/{key}/summary' 1 PRJA-1 /api/v1/issues/PRJA-1/summary agent issue
    row o8 'GET /api/v1/artifacts/{id}/asks' 0 doc-1 /api/v1/artifacts/doc-1/asks agent project
    row b4 'GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}' 0 s-1/file-1 /api/v1/agents/s-1/artifacts/file-1/versions/2 person session
    row o9 'GET /api/v1/issues/{key}/comments' 0 PRJA-1 /api/v1/issues/PRJA-1/comments agent issue
  } > "$ROOT/plan/requests.tsv"
  eval "$(awk 'index($0, "say() {") == 1 { print; exit }' "$JOB/lib.sh")"
  eval "$(awk '!on && index($0, "fail() {") == 1 { print; on = 1; next } on { print; if ($0 == "}") exit }' "$JOB/lib.sh")"
  local f
  for f in v1same_read v1same_budgeted v1same_logs v1same_warm v1same_capture; do
    eval "$(sed -n "/^$f() {/,/^}/p" "$JOB/run.sh")"
  done
  buffercache_read() { echo "$1" >> "$ROOT/buffercache.points"; }
  # The case's servers end with its subshell.
  trap 'kill $(jobs -p) 2> /dev/null' EXIT
}

# row KEY ENTRY TREES TARGET PATH CRED OWNER: one read of the plan, in run.sh's requests.tsv form.
row() {
  local at=none
  [[ $5 != *as_of=* ]] || at=cut
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "trees=$3;as_of=$at;form=plain" "$4" "$5" "$6" "$3" success "$7"
}

# request KEY: the request fake-dispatch.py names for the plan's read KEY.
request() {
  awk -F'\t' -v k="$1" -v agent="$AGENT" -v person="$PERSON" \
    '$1 == k { print $5 " trees=" $7 " cred=" ($6 == "agent" ? agent : person) }' "$ROOT/plan/requests.tsv"
}

# serve NAME ANSWERS: fake-dispatch.py answering as ANSWERS (JSON) says, its access lines in
# $ROOT/NAME.log (which starts with a line of another message) and its events in $ROOT/NAME.events.
serve() {
  local name=$1 port=''
  printf '%s\n' "$2" > "$ROOT/answers-$name.json"
  echo 'time=2026-12-23T20:00:00.000Z level=INFO msg="dispatch: block index" windows=3 texts=0' > "$ROOT/$name.log"
  : > "$ROOT/$name.events"
  python3 "$TESTS/fake-dispatch.py" "$ROOT/plan/requests.tsv" "$ROOT/answers-$name.json" "$ROOT/$name.log" "$ROOT/$name.events" > "$ROOT/$name.out" 2>&1 &
  for _ in $(seq 1 100); do
    port=$(sed -n 's/^PORT //p' "$ROOT/$name.out")
    [ -n "$port" ] && break
    sleep 0.1
  done
  [ -n "$port" ] || { cat "$ROOT/$name.out"; echo "fake-dispatch.py reported no port"; return 1; }
  DISPATCH_URL=http://127.0.0.1:$port
}

# answers KEY JSON-LIST ...: the ANSWERS object of each KEY's request.
answers() {
  local args=() i=0
  while [ "$#" -gt 0 ]; do
    args+=(--arg "k$i" "$(request "$1")" --argjson "v$i" "$2")
    i=$((i + 1))
    shift 2
  done
  jq -n "${args[@]}" '[$ARGS.named | to_entries[] | select(.key | startswith("k"))] as $ks |
    reduce $ks[] as $k ({}; . + {($k.value): $ARGS.named["v" + ($k.key | ltrimstr("k"))]})'
}

# Every budgeted read is sent twice, the warm read first, each with its row's path, trees header and
# credential: the warm read starts with no other read in flight, and nothing starts or ends between
# its start and the recorded read's end. Every ordinary read is sent once. The recorded read's answer
# is in the capture, the warm read's in the sibling capture-warm and only there.
case_order() {
  local out key
  capture_env order
  serve base "$(answers b1 '[{"body":"warm b1"},{"body":"recorded b1"}]' b2 '[{"body":"warm b2"},{"body":"recorded b2"}]' \
    b3 '[{"body":"warm b3"},{"body":"recorded b3"}]' b4 '[{"body":"warm b4"},{"body":"recorded b4"}]')" || return 1
  out=$(v1same_capture "$PHASE_DIR/capture" "$ROOT/plan/requests.tsv" "$ROOT/base.log" 2>&1) || { echo "$out"; return 1; }
  python3 - "$ROOT/plan/requests.tsv" "$ROOT/base.events" "$AGENT" "$PERSON" "$BUDGETED" << 'ORDER' || { echo "$out"; cat "$ROOT/base.events"; return 1; }
import sys
plan, events, agent, person, budgeted = sys.argv[1:]
budgeted = budgeted.split()
creds = {"agent": agent, "person": person}
rows = [line.rstrip("\n").split("\t") for line in open(plan)]
requests = {r[0]: f"{r[4]} trees={r[6]} cred={creds[r[5]]}" for r in rows}
seq = [tuple(line.rstrip("\n").split(" ", 2)) for line in open(events)]
problems = []
for key, request in requests.items():
    starts = [i for i, (kind, _, r) in enumerate(seq) if kind == "start" and r == request]
    if len(starts) != (2 if key in budgeted else 1):
        problems.append(f"{key}: sent {len(starts)} times")
        continue
    if key not in budgeted:
        continue
    i = starts[0]
    window = seq[i:i + 4]
    if [(kind, r) for kind, _, r in window] != [("start", request), ("end", request)] * 2 or \
            window[0][1] != window[1][1] or window[2][1] != window[3][1]:
        problems.append(f"{key}: not warm then recorded with nothing between: {window}")
    in_flight = sum(1 if kind == "start" else -1 for kind, _, _ in seq[:i])
    if in_flight:
        problems.append(f"{key}: its warm read started beside {in_flight} reads")
print("\n".join(problems))
sys.exit(bool(problems))
ORDER
  for key in $BUDGETED; do
    [ "$(cat "$PHASE_DIR/capture/$key.body")" = "recorded $key" ] && [ "$(cat "$PHASE_DIR/capture-warm/$key.body")" = "warm $key" ] ||
      { echo "$key: the capture holds '$(cat "$PHASE_DIR/capture/$key.body")', the warm directory '$(cat "$PHASE_DIR/capture-warm/$key.body" 2> /dev/null)'"; return 1; }
  done
  [ "$(cd "$PHASE_DIR/capture-warm" && ls | tr '\n' ' ')" = 'b1.body b1.status b2.body b2.status b3.body b3.status b4.body b4.status offsets.tsv ' ] ||
    { ls "$PHASE_DIR/capture-warm"; echo "the warm directory holds other files"; return 1; }
  [ "$(cd "$PHASE_DIR/capture" && ls | grep -cE '^[ob][0-9]\.(status|body)$')" = 26 ] && [ "$(wc -l < "$PHASE_DIR/capture/index.jsonl")" = 13 ] &&
    [ "$(cd "$PHASE_DIR/capture" && ls | grep -vE '^[ob][0-9]\.(status|body)$' | tr '\n' ' ')" = 'build.json index.jsonl warm.tsv ' ] ||
    { ls "$PHASE_DIR/capture"; echo "the capture holds other files than each read's, build.json, index.jsonl and warm.tsv"; return 1; }
  [ "$(tr '\n' ' ' < "$ROOT/buffercache.points")" = 'capture-start capture-end ' ] || { cat "$ROOT/buffercache.points"; return 1; }
  want "$out" "IR-V1SAME warm reads: 4 budgeted, warm statuses 200×4, recorded statuses 200×4"
}

# warm.tsv: each budgeted read's warm and recorded statuses, beside the elapsed_ms and db_ms of the
# server's own line of each; where the lines between the read's offsets are not exactly its two, the
# row keeps the statuses, leaves the server's figures out and says why.
case_warm_tsv() {
  local out tsv
  capture_env warm-tsv
  serve base "$(answers \
    b1 '[{"status":503,"body":"{\"code\":\"REFERENCES_TIMEOUT\"}","elapsed_ms":2136,"db_ms":2129},{"status":200,"body":"{\"links\":[]}","elapsed_ms":734,"db_ms":676}]' \
    b2 '[{"elapsed_ms":40,"db_ms":30},{"elapsed_ms":12,"db_ms":9,"lines":2}]' \
    b3 '[{"elapsed_ms":5,"db_ms":4,"lines":0},{"elapsed_ms":6,"db_ms":5}]' \
    b4 '[{"status":503,"elapsed_ms":2001,"db_ms":1990},{"status":503,"elapsed_ms":2003,"db_ms":1995}]')" || return 1
  out=$(v1same_capture "$PHASE_DIR/capture" "$ROOT/plan/requests.tsv" "$ROOT/base.log" 2>&1) || { echo "$out"; return 1; }
  tsv=$(cat "$PHASE_DIR/capture/warm.tsv")
  [ "$(head -n 1 <<< "$tsv")" = $'key\tentry\tvariant\ttarget\twarm_status\twarm_elapsed_ms\twarm_db_ms\trecorded_status\trecorded_elapsed_ms\trecorded_db_ms\tmatch' ] &&
    [ "$(wc -l <<< "$tsv")" = 5 ] &&
    want "$tsv" $'b1\tGET /api/v1/issues/{key}/references\ttrees=0;as_of=none;form=plain\tPRJA-1\t503\t2136\t2129\t200\t734\t676\tmatched' &&
    want "$tsv" $'b2\tGET /api/v1/issues/{key}/references\ttrees=1;as_of=none;form=plain\tPRJA-1\t200\t-\t-\t200\t-\t-\trefused: 3 request lines' &&
    want "$tsv" $'b3\tGET /api/v1/artifacts/{id}/text\ttrees=0;as_of=cut;form=plain\tdoc-1\t200\t-\t-\t200\t-\t-\trefused: 1 request lines' &&
    want "$tsv" $'b4\tGET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}\ttrees=0;as_of=none;form=plain\ts-1/file-1\t503\t2001\t1990\t503\t2003\t1995\tmatched' &&
    want "$out" "IR-V1SAME warm reads: 4 budgeted, warm statuses 200×2 503×2, recorded statuses 200×3 503×1; the server's lines matched 2, refused 2" ||
    { echo "$out"; echo "$tsv"; return 1; }
}

# A warm 503 then a recorded 503 at the base, beside a warm 503 then a recorded 200 at the head, is
# a difference; a warm read that differs beside recorded reads that agree is none: v1same_pair.py
# compares the recorded reads alone.
case_warm_503_differs() {
  local out timeout='{"status":503,"body":"{\"code\":\"REFERENCES_TIMEOUT\"}","elapsed_ms":2136,"db_ms":2129}' links='{"body":"{\"links\":[]}"}'
  capture_env differs
  serve base "$(answers b1 "[$timeout,$timeout]" b2 "[$links]")" || return 1
  PHASE_DIR=$ROOT/base
  out=$(v1same_capture "$ROOT/base/capture" "$ROOT/plan/requests.tsv" "$ROOT/base.log" 2>&1) || { echo "$out"; return 1; }
  serve head "$(answers b1 "[$timeout,$links]" b2 "[$timeout,$links]")" || return 1
  PHASE=v1same-head PHASE_DIR=$ROOT/head
  out+=$'\n'$(v1same_capture "$ROOT/head/capture" "$ROOT/plan/requests.tsv" "$ROOT/head.log" 2>&1) || { echo "$out"; return 1; }
  want "$(cat "$ROOT/base/capture/warm.tsv")" $'b1\tGET /api/v1/issues/{key}/references\ttrees=0;as_of=none;form=plain\tPRJA-1\t503\t2136\t2129\t503\t2136\t2129\tmatched' &&
    want "$(cat "$ROOT/head/capture/warm.tsv")" $'b1\tGET /api/v1/issues/{key}/references\ttrees=0;as_of=none;form=plain\tPRJA-1\t503\t2136\t2129\t200\t1\t1\tmatched' &&
    want "$(cat "$ROOT/head/capture/warm.tsv")" $'b2\tGET /api/v1/issues/{key}/references\ttrees=1;as_of=none;form=plain\tPRJA-1\t503\t2136\t2129\t200\t1\t1\tmatched' ||
    { echo "$out"; cat "$ROOT/base/capture/warm.tsv" "$ROOT/head/capture/warm.tsv"; return 1; }
  printf 'GET /api/v1/issues/{key}\tissue\ttrees=0;as_of=none;form=plain\n' > "$ROOT/plan/required.tsv"
  out=$(python3 "$JOB/v1same_pair.py" "$ROOT/plan" "$ROOT/base/capture" "$ROOT/head/capture" "$ROOT/pair")
  [ $? = 1 ] && want "$out" "of 13 reads, 1 differences, 0 required cells with no equal read" &&
    want "$(cat "$ROOT/pair/differences.txt")" "b1 GET /api/v1/issues/{key}/references trees=0;as_of=none;form=plain PRJA-1: the base answered 503, the head 200" &&
    ! grep -q '^b2 ' "$ROOT/pair/differences.txt" ||
    { echo "$out"; cat "$ROOT/pair/differences.txt"; return 1; }
}

CASES=(order warm_tsv warm_503_differs)
[ "$#" = 0 ] || CASES=("$@")
failed=0
for c in "${CASES[@]}"; do
  if ("case_$c") > "$WORK/$c.log" 2>&1; then
    echo "PASS $c"
  else
    echo "FAIL $c"
    tail -n 25 "$WORK/$c.log" | sed 's/^/  | /'
    failed=1
  fi
done
exit "$failed"
