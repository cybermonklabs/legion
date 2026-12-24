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
# A read cut off at the references closure's bound, as Dispatch answers it.
T='{"status":503,"body":"{\"code\":\"REFERENCES_TIMEOUT\",\"error\":\"the issue reference closure ran past its 2s bound\"}","elapsed_ms":2076,"db_ms":2070}'
export LC_ALL=C

want() { grep -qF -- "$2" <<< "$1" || { echo "MISSING: $2"; return 1; }; }
tsv() { local IFS=$'\t'; printf '%s\n' "$*"; }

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
  for f in v1same_read v1same_budgeted v1same_bound_hit v1same_logs v1same_warm v1same_capture; do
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

# capture NAME: v1same_capture into $PHASE_DIR/capture against the server NAME; its output in CAPTURED.
capture() {
  CAPTURED=$(v1same_capture "$PHASE_DIR/capture" "$ROOT/plan/requests.tsv" "$ROOT/$1.log" 2>&1) || { echo "$CAPTURED"; return 1; }
}

# sent NAME COUNTS: the server NAME got each ordinary read once and each budgeted read KEY of COUNTS
# ("KEY=K ...") K+1 times, each with its row's path, trees header and credential: K warm reads, then
# the recorded read, each starting after the one before it ended, the first with no other read in
# flight, and nothing starting or ending among them.
sent() {
  python3 - "$ROOT/plan/requests.tsv" "$ROOT/$1.events" "$AGENT" "$PERSON" "$2" << 'SENT' || { cat "$ROOT/$1.events"; return 1; }
import sys
plan, events, agent, person, counts = sys.argv[1:]
counts = {key: int(k) for key, k in (pair.split("=") for pair in counts.split())}
creds = {"agent": agent, "person": person}
rows = [line.rstrip("\n").split("\t") for line in open(plan)]
requests = {r[0]: f"{r[4]} trees={r[6]} cred={creds[r[5]]}" for r in rows}
seq = [tuple(line.rstrip("\n").split(" ", 2)) for line in open(events)]
problems = []
for key, request in requests.items():
    starts = [i for i, (kind, _, r) in enumerate(seq) if kind == "start" and r == request]
    reads = counts.get(key, 0) + 1
    if len(starts) != reads:
        problems.append(f"{key}: sent {len(starts)} times, want {reads}")
        continue
    if key not in counts:
        continue
    i = starts[0]
    window = seq[i:i + 2 * reads]
    if [(kind, r) for kind, _, r in window] != [("start", request), ("end", request)] * reads or \
            any(window[j][1] != window[j + 1][1] for j in range(0, 2 * reads, 2)):
        problems.append(f"{key}: not {reads - 1} warm reads and then the recorded read with nothing among them: {window}")
    in_flight = sum(1 if kind == "start" else -1 for kind, _, _ in seq[:i])
    if in_flight:
        problems.append(f"{key}: its first warm read started beside {in_flight} reads")
print("\n".join(problems))
sys.exit(bool(problems))
SENT
}

# A REFERENCES_TIMEOUT 503 and then a 200: two warm reads, the recorded read after them.
case_two_warm_reads() {
  capture_env two
  serve base "$(answers b1 "[$T,{\"body\":\"warm b1 2\"},{\"body\":\"recorded b1\"}]")" || return 1
  capture base && sent base 'b1=2 b2=1 b3=1 b4=1' || return 1
  [ "$(head -n 1 "$PHASE_DIR/capture-warm/b1.1.status")" = 503 ] && [ "$(cat "$PHASE_DIR/capture-warm/b1.2.body")" = 'warm b1 2' ] &&
    [ "$(cat "$PHASE_DIR/capture/b1.body")" = 'recorded b1' ] || { ls "$PHASE_DIR/capture-warm"; echo "the capture holds '$(cat "$PHASE_DIR/capture/b1.body")'"; return 1; }
}

# Ten REFERENCES_TIMEOUT 503s: no eleventh warm read, and the recorded read is sent and kept anyway.
# Each warm read keeps its own files and warm.tsv row, warm10 among them.
case_ten_warm_reads() {
  local n want_rows
  capture_env ten
  serve base "$(answers b1 "[$T]")" || return 1
  capture base && sent base 'b1=10 b2=1 b3=1 b4=1' || return 1
  [ -e "$PHASE_DIR/capture-warm/b1.10.status" ] && [ ! -e "$PHASE_DIR/capture-warm/b1.11.status" ] &&
    [ "$(head -n 1 "$PHASE_DIR/capture/b1.status")" = 503 ] || { ls "$PHASE_DIR/capture-warm"; return 1; }
  want_rows=$( { for n in $(seq 1 10); do echo "warm$n 503 10 matched"; done; echo 'recorded 503 10 matched'; } | tr '\n' ' ')
  [ "$(awk -F'\t' '$1 == "b1" { print $5, $6, $9, $10 }' "$PHASE_DIR/capture/warm.tsv" | tr '\n' ' ')" = "$want_rows" ] ||
    { cat "$PHASE_DIR/capture/warm.tsv"; return 1; }
}

# A 503 with another code ends the warming after its one warm read.
case_other_503_stops() {
  capture_env other
  serve base "$(answers b1 '[{"status":503,"body":"{\"code\":\"STORE_UNAVAILABLE\"}"},{"body":"recorded b1"}]')" || return 1
  capture base && sent base 'b1=1 b2=1 b3=1 b4=1' || return 1
  [ "$(cat "$PHASE_DIR/capture/b1.body")" = 'recorded b1' ] || { echo "the capture holds '$(cat "$PHASE_DIR/capture/b1.body")'"; return 1; }
}

# A 200 first: one warm read for every budgeted read.
case_first_200() {
  capture_env first
  serve base '{}' || return 1
  capture base && sent base 'b1=1 b2=1 b3=1 b4=1'
}

# Each rule beside the others in one capture: no read among a budgeted read's warm reads and its
# recorded read, which is sent once. The recorded answer is in the capture; each warm read's is in
# the sibling capture-warm under its attempt's number, and only there.
case_order() {
  local key f want_files
  capture_env order
  serve base "$(answers b1 "[$T,{\"body\":\"warm b1 2\"},{\"body\":\"recorded b1\"}]" b2 "[$T]" \
    b3 '[{"status":503,"body":"{\"code\":\"STORE_UNAVAILABLE\"}"},{"body":"recorded b3"}]' \
    b4 '[{"body":"warm b4 1"},{"body":"recorded b4"}]')" || return 1
  capture base && sent base 'b1=2 b2=10 b3=1 b4=1' || return 1
  for key in b1 b3 b4; do
    [ "$(cat "$PHASE_DIR/capture/$key.body")" = "recorded $key" ] || { echo "$key: the capture holds '$(cat "$PHASE_DIR/capture/$key.body")'"; return 1; }
  done
  [ "$(cat "$PHASE_DIR/capture-warm/b4.1.body")" = 'warm b4 1' ] && [ "$(head -n 1 "$PHASE_DIR/capture/b2.status")" = 503 ] || return 1
  want_files=$( { for f in b1.1 b1.2 $(printf 'b2.%s ' $(seq 1 10)) b3.1 b4.1; do echo "$f.body"; echo "$f.status"; done; echo offsets.tsv; } | sort | tr '\n' ' ')
  [ "$(cd "$PHASE_DIR/capture-warm" && ls | tr '\n' ' ')" = "$want_files" ] ||
    { ls "$PHASE_DIR/capture-warm"; echo "the warm directory holds other files"; return 1; }
  [ "$(cd "$PHASE_DIR/capture" && ls | grep -cE '^[ob][0-9]\.(status|body)$')" = 26 ] && [ "$(wc -l < "$PHASE_DIR/capture/index.jsonl")" = 13 ] &&
    [ "$(cd "$PHASE_DIR/capture" && ls | grep -vE '^[ob][0-9]\.(status|body)$' | tr '\n' ' ')" = 'build.json index.jsonl warm.tsv ' ] ||
    { ls "$PHASE_DIR/capture"; echo "the capture holds other files than each read's, build.json, index.jsonl and warm.tsv"; return 1; }
  [ "$(tr '\n' ' ' < "$ROOT/buffercache.points")" = 'capture-start capture-end ' ] || { cat "$ROOT/buffercache.points"; return 1; }
  want "$CAPTURED" "IR-V1SAME warm reads: 4 budgeted, warm reads per target 1×2 2×1 10×1, warm statuses 200×2 503×12, recorded statuses 200×3 503×1" ||
    { echo "$CAPTURED"; return 1; }
}

# warm.tsv: a row for each warm read and one for the recorded read of each budgeted read, each with
# its status and the elapsed_ms and db_ms of the server's own line, and the read's count of warm
# reads. Where the lines between the read's offsets are not exactly its own, here a warm read's
# extra line, the rows keep their statuses, leave the server's figures out and say why.
case_warm_tsv() {
  local e1='GET /api/v1/issues/{key}/references' v0='trees=0;as_of=none;form=plain' v1='trees=1;as_of=none;form=plain' want_tsv refusal b2 e n
  capture_env warm-tsv
  b2=$(for e in $(seq 2001 2010) 2023; do printf '%s,' "${T/2076/$e}"; done)
  serve base "$(answers \
    b1 "[$T,{\"elapsed_ms\":1901,\"db_ms\":1890},{\"elapsed_ms\":389,\"db_ms\":380}]" \
    b2 "[${b2%,}]" \
    b3 '[{"elapsed_ms":5,"db_ms":4,"lines":2},{"elapsed_ms":6,"db_ms":5}]' \
    b4 '[{"elapsed_ms":7,"db_ms":6},{"elapsed_ms":8,"db_ms":7}]')" || return 1
  capture base || return 1
  refusal='refused: 3 request lines between the offsets, want 2 (1 warm read, then the recorded read)'
  want_tsv=$(
    tsv key entry variant target read status elapsed_ms db_ms warm_reads match
    tsv b1 "$e1" "$v0" PRJA-1 warm1 503 2076 2070 2 matched
    tsv b1 "$e1" "$v0" PRJA-1 warm2 200 1901 1890 2 matched
    tsv b1 "$e1" "$v0" PRJA-1 recorded 200 389 380 2 matched
    for n in $(seq 1 10); do tsv b2 "$e1" "$v1" PRJA-1 "warm$n" 503 $((2000 + n)) 2070 10 matched; done
    tsv b2 "$e1" "$v1" PRJA-1 recorded 503 2023 2070 10 matched
    tsv b3 'GET /api/v1/artifacts/{id}/text' 'trees=0;as_of=cut;form=plain' doc-1 warm1 200 - - 1 "$refusal"
    tsv b3 'GET /api/v1/artifacts/{id}/text' 'trees=0;as_of=cut;form=plain' doc-1 recorded 200 - - 1 "$refusal"
    tsv b4 'GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}' "$v0" s-1/file-1 warm1 200 7 6 1 matched
    tsv b4 'GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}' "$v0" s-1/file-1 recorded 200 8 7 1 matched
  )
  [ "$(cat "$PHASE_DIR/capture/warm.tsv")" = "$want_tsv" ] ||
    { diff <(echo "$want_tsv") "$PHASE_DIR/capture/warm.tsv"; return 1; }
  want "$CAPTURED" "IR-V1SAME warm reads: 4 budgeted, warm reads per target 1×2 2×1 10×1, warm statuses 200×3 503×11, recorded statuses 200×3 503×1; the server's lines matched 3, refused 1" ||
    { echo "$CAPTURED"; return 1; }
}

# Ten warm 503s and a recorded 503 at the base, beside a warm 503, a warm 200 and a recorded 200 at
# the head, is a difference; warm reads that differ beside recorded reads that agree are none:
# v1same_pair.py compares the recorded reads alone.
case_warm_503_differs() {
  local e1='GET /api/v1/issues/{key}/references' v0='trees=0;as_of=none;form=plain' v1='trees=1;as_of=none;form=plain'
  local links='{"body":"{\"links\":[]}"}' out
  capture_env differs
  serve base "$(answers b1 "[$T]" b2 "[$links]")" || return 1
  PHASE_DIR=$ROOT/base
  capture base || return 1
  serve head "$(answers b1 "[$T,$links]" b2 "[$T,$links]")" || return 1
  PHASE=v1same-head PHASE_DIR=$ROOT/head
  capture head || return 1
  want "$(cat "$ROOT/base/capture/warm.tsv")" "$(tsv b1 "$e1" "$v0" PRJA-1 recorded 503 2076 2070 10 matched)" &&
    want "$(cat "$ROOT/head/capture/warm.tsv")" "$(tsv b1 "$e1" "$v0" PRJA-1 recorded 200 1 1 2 matched)" &&
    want "$(cat "$ROOT/head/capture/warm.tsv")" "$(tsv b2 "$e1" "$v1" PRJA-1 warm1 503 2076 2070 2 matched)" &&
    want "$(cat "$ROOT/head/capture/warm.tsv")" "$(tsv b2 "$e1" "$v1" PRJA-1 recorded 200 1 1 2 matched)" ||
    { cat "$ROOT/base/capture/warm.tsv" "$ROOT/head/capture/warm.tsv"; return 1; }
  printf 'GET /api/v1/issues/{key}\tissue\ttrees=0;as_of=none;form=plain\n' > "$ROOT/plan/required.tsv"
  out=$(python3 "$JOB/v1same_pair.py" "$ROOT/plan" "$ROOT/base/capture" "$ROOT/head/capture" "$ROOT/pair")
  [ $? = 1 ] && want "$out" "of 13 reads, 1 differences, 0 required cells with no equal read" &&
    want "$(cat "$ROOT/pair/differences.txt")" "b1 $e1 trees=0;as_of=none;form=plain PRJA-1: the base answered 503, the head 200" &&
    ! grep -q '^b2 ' "$ROOT/pair/differences.txt" ||
    { echo "$out"; cat "$ROOT/pair/differences.txt"; return 1; }
}

CASES=(two_warm_reads ten_warm_reads other_503_stops first_200 order warm_tsv warm_503_differs)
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
