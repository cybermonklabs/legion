#!/usr/bin/env bash
# test-v1same.sh [CASE...]: script tests of c-v1-same's capture (run.sh's v1same_capture with
# v1same_read, v1same_warm and the page cache read of the comments loader's relations, as run.sh
# defines them) against fake-dispatch.py on 127.0.0.1, in the issue pod with no database, of two such
# captures compared by v1same_pair.py, of each side's settle before its capture (v1same_settle,
# the fill wait it calls and lib.sh's one source wait, one_source_settle, with its DRAIN lines), and
# of lib.sh's block/window/text debt read with and without artifact_version_forms. The
# buffer cache reading is a stub that records its points, q answers
# as the database does and the data directory is a fake one. Each case prints PASS or FAIL; the run
# exits 1 if any fails. JOB_DIR (default the parent) points it at a copy of the scripts, which
# controls.sh breaks.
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
# without trees, b4 a person's), the capture's functions from run.sh and a data directory
# ($ROOT/pgdata) whose four relations q names (PAGE_CACHE_SEGMENTS).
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
  for f in v1same_read v1same_budgeted v1same_bound_hit v1same_logs v1same_warm v1same_page_cache_files v1same_page_cache_read v1same_capture; do
    eval "$(sed -n "/^$f() {/,/^}/p" "$JOB/run.sh")"
  done
  eval "$(grep '^V1SAME_PAGE_CACHE_RELATIONS=' "$JOB/run.sh")"
  buffercache_read() { echo "$1" >> "$ROOT/buffercache.points"; }
  # comments has three segments beside its free space map and visibility map, graph_nodes two, each
  # index one; q gives each relation's first segment, and no file for those PAGE_CACHE_ABSENT names.
  local seg
  mkdir -p "$ROOT/pgdata/base/5"
  for seg in 16400:3000 16400.1:2000 16400.2:1000 16400_fsm:24 16400_vm:8 16410:500 16420:4000 16420.1:100 16430:700; do
    head -c "${seg#*:}" /dev/zero > "$ROOT/pgdata/base/5/${seg%:*}"
  done
  q() {
    local r n=16400
    [[ $2 == *pg_relation_filepath* ]] || return 1
    for r in comments comments_id_text graph_nodes graph_nodes_pkey; do
      if [[ " ${PAGE_CACHE_ABSENT:-} " == *" $r "* ]]; then echo "$r|"; else echo "$r|$ROOT/pgdata/base/5/$n"; fi
      n=$((n + 10))
    done
  }
  # Each read of a file of the data directory is an event of the server serve started last, among
  # its requests' starts and ends, so a case places the page cache read among the capture's reads.
  cat() {
    local a
    for a; do [[ $a != "$ROOT/pgdata/"* ]] || echo "read 0 $a" >> "$EVENTS"; done
    command cat "$@"
  }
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
  DISPATCH_URL=http://127.0.0.1:$port EVENTS=$ROOT/$name.events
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
# flight, and nothing starting or ending among them. The file reads among its events are
# page_cache_read_at's.
sent() {
  python3 - "$ROOT/plan/requests.tsv" "$ROOT/$1.events" "$AGENT" "$PERSON" "$2" << 'SENT' || { cat "$ROOT/$1.events"; return 1; }
import sys
plan, events, agent, person, counts = sys.argv[1:]
counts = {key: int(k) for key, k in (pair.split("=") for pair in counts.split())}
creds = {"agent": agent, "person": person}
rows = [line.rstrip("\n").split("\t") for line in open(plan)]
requests = {r[0]: f"{r[4]} trees={r[6]} cred={creds[r[5]]}" for r in rows}
seq = [tuple(line.rstrip("\n").split(" ", 2)) for line in open(events) if line.startswith(("start ", "end "))]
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

# Every segment of the main fork of each of the four relations, and no other file.
PAGE_CACHE_SEGMENTS='16400 16400.1 16400.2 16410 16420 16420.1 16430'

# page_cache_read_at NAME KEY: among the server NAME's events, each file of PAGE_CACHE_SEGMENTS read
# once, in one run, with no read of the plan in flight, and the first read the server got after them
# KEY's first.
page_cache_read_at() {
  python3 - "$ROOT/plan/requests.tsv" "$ROOT/$1.events" "$AGENT" "$PERSON" "$2" "$ROOT/pgdata/base/5" "$PAGE_CACHE_SEGMENTS" << 'AT' || { cat "$ROOT/$1.events"; return 1; }
import sys
plan, events, agent, person, key, data, segments = sys.argv[1:]
creds = {"agent": agent, "person": person}
rows = [line.rstrip("\n").split("\t") for line in open(plan)]
requests = {r[0]: f"{r[4]} trees={r[6]} cred={creds[r[5]]}" for r in rows}
seq = [line.rstrip("\n").split(" ", 2) for line in open(events)]
want = sorted(f"{data}/{s}" for s in segments.split())
reads = [i for i, (kind, _, _) in enumerate(seq) if kind == "read"]
if sorted(seq[i][2] for i in reads) != want:
    sys.exit(f"read {[seq[i][2] for i in reads]}, want each of {want} once")
if reads != list(range(reads[0], reads[0] + len(reads))):
    sys.exit(f"the file reads are not one run: {reads}")
in_flight = sum(1 if kind == "start" else -1 for kind, _, _ in seq[:reads[0]])
if in_flight:
    sys.exit(f"the file reads started beside {in_flight} reads")
after = seq[reads[-1] + 1] if reads[-1] + 1 < len(seq) else None
if after is None or after[0] != "start" or after[2] != requests[key]:
    sys.exit(f"the first read after the file reads is {after}, want {key}'s first ({requests[key]})")
AT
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

# The page cache read comes once, after every read before the first references target (b1) has
# ended and before b1's first warm read: not before b0, a budgeted read of another route before it,
# and not after b1. It reads every segment of each relation's main fork, and no other file.
case_page_cache_order() {
  local d
  capture_env page-order
  {
    row o1 'GET /api/v1/issues/{key}' 0 PRJA-1 /api/v1/issues/PRJA-1 agent issue
    row b0 'GET /api/v1/artifacts/{id}/text' 0 doc-1 /api/v1/artifacts/doc-1/text agent issue
    row o2 'GET /api/v1/issues/{key}/summary' 0 PRJA-1 /api/v1/issues/PRJA-1/summary agent issue
    row b1 'GET /api/v1/issues/{key}/references' 0 PRJA-1 /api/v1/issues/PRJA-1/references agent issue
    row o3 'GET /api/v1/artifacts/{id}' 0 doc-1 /api/v1/artifacts/doc-1 agent issue
    row b2 'GET /api/v1/issues/{key}/references' 1 PRJA-1 /api/v1/issues/PRJA-1/references agent issue
  } > "$ROOT/plan/requests.tsv"
  serve base '{}' || return 1
  capture base && sent base 'b0=1 b1=1 b2=1' && page_cache_read_at base b1 || return 1
  d=$ROOT/pgdata/base/5
  want "$CAPTURED" "IR-V1SAME-PAGE-CACHE phase=v1same-base before b1, the first references target: 7 files, 11300 bytes, " &&
    want "$CAPTURED" " s: comments $d/16400 3000, comments $d/16400.1 2000, comments $d/16400.2 1000, comments_id_text $d/16410 500, graph_nodes $d/16420 4000, graph_nodes $d/16420.1 100, graph_nodes_pkey $d/16430 700" &&
    [ "$(grep -c 'V1SAME-PAGE-CACHE' <<< "$CAPTURED")" = 1 ] || { echo "$CAPTURED"; return 1; }
}

# Each side's capture reads the files alike, the base's (v1same-base) and the head's (v1same-head),
# right before b1, the first references target of both.
case_page_cache_both_sides() {
  local side
  capture_env sides
  for side in base head; do
    serve "$side" '{}' || return 1
    PHASE=v1same-$side PHASE_DIR=$ROOT/$side
    capture "$side" && sent "$side" 'b1=1 b2=1 b3=1 b4=1' && page_cache_read_at "$side" b1 || return 1
    want "$CAPTURED" "IR-V1SAME-PAGE-CACHE phase=v1same-$side before b1, the first references target: 7 files, 11300 bytes, " ||
      { echo "$CAPTURED"; return 1; }
  done
}

# A relation that database dispatch lacks stops the capture's caller with its line, before any read.
case_page_cache_relation_missing() {
  local out
  capture_env missing
  serve base '{}' || return 1
  out=$(PAGE_CACHE_ABSENT=graph_nodes_pkey; v1same_capture "$PHASE_DIR/capture" "$ROOT/plan/requests.tsv" "$ROOT/base.log" 2>&1; echo "the caller went on")
  [ $? = 1 ] && want "$out" "IR-FAILED V1SAME-PAGE-CACHE dispatch's schema public holds no graph_nodes_pkey with a file" &&
    [[ $out != *'the caller went on'* ]] && [ ! -s "$ROOT/base.events" ] || { echo "$out"; cat "$ROOT/base.events"; return 1; }
}

# settle_env NAME: run.sh's v1same_settle, the fill wait and lib.sh's one source wait it calls, under
# $WORK/NAME: LOG, the reset's log, registers definition DEF; q answers COUNT_TABLE (t or f) to the
# read of the count's table, FILL_ROWS' nth (its last for every later read) to the nth read of DEF's
# row, each drain table's name to its to_regclass while ONE_SOURCE is present (the default), none
# where it is absent, DRAIN_ROWS (0) to a drain table's count and ONE_SOURCE_READS' nth (its last for
# every later read; 0) to the nth read of the one source queues, keeping each statement in q.log;
# sleep keeps the seconds asked for in sleeps and moves SECONDS on by them, or by SLEEP_STEP where a
# case sets it, in place of waiting.
settle_env() {
  local f
  ROOT=$WORK/$1
  P=IR LOG=$WORK/$1/dispatch.log V1SAME_SETTLED='' STARTED='2026-12-24 02:43:41.5+00' ENDED='2026-12-24 02:51:20.25+00'
  DEF=$(printf definition | sha256sum | cut -d' ' -f1)
  ONE_SOURCE=present DRAIN_ROWS=0 ONE_SOURCE_READS=(0)
  mkdir -p "$ROOT"
  printf 'time=2026-12-24T02:43:41.000Z level=INFO msg="dispatch: backlink count definition registered" definition=%s\n' "$DEF" > "$LOG"
  eval "$(awk 'index($0, "say() {") == 1 { print; exit }' "$JOB/lib.sh")"
  eval "$(awk '!on && index($0, "fail() {") == 1 { print; on = 1; next } on { print; if ($0 == "}") exit }' "$JOB/lib.sh")"
  eval "$(sed -n -e '/^DRAIN_TABLES=/p' -e '/^FILE_TEXT_UNTRIED=/p' -e '/^declare -gA DRAIN_UNWAITED=(/,/^)/p' "$JOB/lib.sh")"
  for f in drains one_source_settle; do
    eval "$(sed -n "/^$f() {/,/^}/p" "$JOB/lib.sh")"
  done
  for f in backlink_count_table backlink_fill_read wait_backlink_fill v1same_settle; do
    eval "$(sed -n "/^$f() {/,/^}/p" "$JOB/run.sh")"
  done
  q() {
    local n
    echo "$2" >> "$ROOT/q.log"
    case $2 in
      *"to_regclass('public.issue_backlink_count_definitions')"*) echo "$COUNT_TABLE" ;;
      *"where id = '$DEF'"*)
        n=$(grep -c "where id = '$DEF'" "$ROOT/q.log")
        echo "${FILL_ROWS[$((n < ${#FILL_ROWS[@]} ? n - 1 : ${#FILL_ROWS[@]} - 1))]}"
        ;;
      *"to_regclass('public."*) [ "$ONE_SOURCE" = absent ] || sed -n "s/.*to_regclass('\(public\.[a-z_]*\)').*/\1/p" <<< "$2" ;;
      "select (select count(*) from public.refs_one_source_owed)"*)
        n=$(grep -c '^select (select count(\*) from public.refs_one_source_owed)' "$ROOT/q.log")
        echo "${ONE_SOURCE_READS[$((n < ${#ONE_SOURCE_READS[@]} ? n - 1 : ${#ONE_SOURCE_READS[@]} - 1))]}"
        ;;
      "select count(*) from public."*) echo "$DRAIN_ROWS" ;;
      *) return 1 ;;
    esac
  }
  sleep() { echo "$1" >> "$ROOT/sleeps"; SECONDS=$((SECONDS + ${SLEEP_STEP:-$1})); }
}

# The base, whose database holds no backlink count, waits for no fill; the head reads its
# definition's row each 10 s until it has fill_ended_at. Then each side reads the one source queues
# 5 s apart until three reads give 0. Each side's line, and V1SAME_SETTLED, which the verdict gives,
# name what it waited for: the head's its definition, both times and its seconds, and each side's
# one source wait.
case_settle_waits_for_fill() {
  local base_line="base holds no backlink count, so no fill: its settle is reset_on's kept count wait and the block index wait; one source queues: read 0 after " rest
  settle_env waits
  rest=" s for the backlink count fill: definition $DEF fill_started_at=$STARTED fill_ended_at=$ENDED; one source queues: read 0 after "
  COUNT_TABLE=f
  v1same_settle base "$LOG" > "$ROOT/base.out" || return 1
  ! grep -q 'where id' "$ROOT/q.log" || { cat "$ROOT/q.log"; echo "the base read a fill"; return 1; }
  COUNT_TABLE=t FILL_ROWS=("$STARTED|" "$STARTED|" "$STARTED|$ENDED")
  v1same_settle head "$LOG" > "$ROOT/head.out" || return 1
  [ "$(grep -c "where id = '$DEF'" "$ROOT/q.log")" = 3 ] && [ "$(tr '\n' ' ' < "$ROOT/sleeps")" = '5 5 10 10 5 5 ' ] &&
    [[ $(grep '^IR-V1SAME-SETTLE' "$ROOT/base.out") == "IR-V1SAME-SETTLE $base_line"1[0-2]" s" ]] &&
    [[ $(grep '^IR-V1SAME-SETTLE' "$ROOT/head.out") == "IR-V1SAME-SETTLE head waited "2[0-2]"$rest"1[0-2]" s" ]] &&
    [[ $V1SAME_SETTLED == "$base_line"1[0-2]" s; head waited "2[0-2]"$rest"1[0-2]" s" ]] ||
    { cat "$ROOT/base.out" "$ROOT/head.out" "$ROOT/q.log"; echo "V1SAME_SETTLED=$V1SAME_SETTLED"; return 1; }
}

# A fill that has not ended at the wait's 2 h bound stops the settle's caller with a line naming the
# definition and its fill_started_at, and prints no V1SAME-SETTLE. The wait sleeps 10 s between
# reads; each sleep moves the clock 600 s on here, so the bound comes after 12 sleeps, not 720.
case_settle_fill_never_ends() {
  local out
  settle_env never
  COUNT_TABLE=t FILL_ROWS=("$STARTED|") SLEEP_STEP=600
  out=$(v1same_settle head "$LOG"; echo "the caller went on")
  [ $? = 1 ] && want "$out" "IR-FAILED the backlink count's fill did not end within 2 h: definition $DEF (the last identity line of $LOG), fill_started_at=$STARTED fill_ended_at=none" &&
    [[ $out != *V1SAME-SETTLE* && $out != *'the caller went on'* ]] && [ "$(sort -u "$ROOT/sleeps")" = 10 ] &&
    [ "$(wc -l < "$ROOT/sleeps")" -ge 11 ] && [ "$(grep -c "where id = '$DEF'" "$ROOT/q.log")" = $(($(wc -l < "$ROOT/sleeps") + 1)) ] ||
    { echo "$out" | tail -n 5; cat "$ROOT/sleeps"; grep -c "where id = '$DEF'" "$ROOT/q.log"; return 1; }
}

# The one source wait reads the two queues, the seed's unread kinds and the untried file texts until
# three reads in a row give 0: a queue that empties and fills again (3, 0, 2, then 0) starts the
# count of calm reads again. DRAIN lines name each of the five tables at the wait's start and end,
# the three it waits on and the two it only counts, each with its reason.
case_one_source_waits() {
  local out
  settle_env waits-one-source
  ONE_SOURCE_READS=(3 0 2 0) DRAIN_ROWS=4
  out=$(one_source_settle head v1same) || { echo "$out"; return 1; }
  [ "$(grep -c '^select (select count' "$ROOT/q.log")" = 6 ] && [ "$(tr '\n' ' ' < "$ROOT/sleeps")" = '5 5 5 5 5 ' ] &&
    want "$out" "IR-DRAIN v1same-start build=head db=dispatch refs_one_source_owed=4 waited on" &&
    want "$out" "IR-DRAIN v1same-start build=head db=dispatch refs_one_source_seed_owed=4 seed_kinds_unread=4 waited on" &&
    want "$out" "IR-DRAIN v1same-start build=head db=dispatch file_text=4 untried=4 waited on" &&
    want "$out" "IR-DRAIN v1same-start build=head db=dispatch delivery_owed_envelopes=4 not waited on: its drain, the delivery reconcile, idles without a GitHub App key" &&
    want "$out" "IR-DRAIN v1same-end build=head db=dispatch merge_window_base_moves_owed=4 not waited on: its drain, the merge window reconcile, starts only with DISPATCH_MERGE_WINDOW_REPOS" &&
    grep -qE '^IR-ONE-SOURCE-SETTLED build=head at=v1same db=dispatch read 0 after 2[5-7] s$' <<< "$out" &&
    want "$(grep -m1 '^select (select count' "$ROOT/q.log")" "select (select count(*) from public.refs_one_source_owed) + (select count(*) from public.refs_one_source_seed_owed) + (select count(*) from public.refs_one_source_seed_cursor where done_at is null) + (select count(*) from public.file_text where state = 'pending' and failures = 0)" ||
    { echo "$out"; cat "$ROOT/sleeps"; return 1; }
}

# The copy's ready-wait: run.sh's template lines from the block-index wait to the swap, with that
# wait, the kept count wait and the swap as stubs that record their order. The swap comes only after
# the queues the template's server drains read 0 three times (reads 4, 1, 0, 0, 0), under the
# template's own bound, so the copy stores none owed, as the restored copy's read then requires.
case_template_waits_for_drains() {
  local out
  settle_env template
  ONE_SOURCE_READS=(4 1 0) DRAIN_ROWS=2 PHASE_DIR=$ROOT TEMPLATE_READINESS_SECONDS=68000
  wait_store_block_index() { echo "WAIT $1 $3" >> "$ROOT/order"; }
  kept_settle_dispatch() { echo "KEPT $1 $2" >> "$ROOT/order"; }
  swap_template() { echo "SWAP after $(grep -c '^select (select count' "$ROOT/q.log") queue reads" >> "$ROOT/order"; }
  out=$(eval "$(sed -n '/^wait_store_block_index base-template /,/^swap_template$/p' "$JOB/run.sh")" 2>&1) || { echo "$out"; return 1; }
  [ "$(tr '\n' ';' < "$ROOT/order")" = 'WAIT base-template 68000;KEPT base-template 68000;SWAP after 5 queue reads;' ] &&
    want "$out" "IR-DRAIN template-start build=base-template db=dispatch file_text=2 untried=2 waited on" &&
    want "$out" "IR-DRAIN template-end build=base-template db=dispatch refs_one_source_owed=2 waited on" &&
    grep -qE '^IR-ONE-SOURCE-SETTLED build=base-template at=template db=dispatch read 0 after 2[0-2] s$' <<< "$out" &&
    want "$(grep -m1 '^select (select count' "$ROOT/q.log")" "(select count(*) from public.file_text where state = 'pending' and failures = 0)" ||
    { echo "$out"; cat "$ROOT/order"; return 1; }
}

# Each count of the template's wait (its READINESS record) prints the drain tables' DRAIN lines with
# it; the other builds' records (the base's and the head's waits on their clones) print none.
case_readiness_prints_drains() {
  local out
  settle_env readiness
  DRAIN_ROWS=3 READINESS_LIMIT=68000 BLOCK_INDEX_COUNTS='5|0|9|0|0|1'
  eval "$(sed -n '/^store_block_index_record() {/,/^}/p' "$JOB/lib.sh")"
  out=$(store_block_index_record base-template progress 300 "$ROOT/evidence" && store_block_index_record base progress 30 "$ROOT/evidence") ||
    { echo "$out"; return 1; }
  want "$out" "IR-READINESS build=base-template stage=progress seconds=300 limit_seconds=68000 document_index=5 document_windows=0 comment_windows=9" &&
    want "$out" "IR-DRAIN readiness-progress build=base-template db=dispatch refs_one_source_seed_owed=3 seed_kinds_unread=3 waited on" &&
    want "$out" "IR-DRAIN readiness-progress build=base-template db=dispatch file_text=3 untried=3 waited on" &&
    want "$out" "IR-READINESS build=base stage=progress seconds=30" &&
    [ "$(grep -c '^IR-DRAIN ' <<< "$out")" = 5 ] || { echo "$out"; return 1; }
}

# A database that holds none of the tables (a base older than main's one source rule) waits for
# nothing and says so; each DRAIN line names its table absent.
case_one_source_absent() {
  local out
  settle_env absent
  ONE_SOURCE=absent
  out=$(one_source_settle base v1same) || { echo "$out"; return 1; }
  [ ! -e "$ROOT/sleeps" ] && ! grep -q '^select (select count' "$ROOT/q.log" &&
    want "$out" "IR-DRAIN v1same-start build=base db=dispatch refs_one_source_owed absent" &&
    want "$out" "IR-DRAIN v1same-start build=base db=dispatch merge_window_base_moves_owed absent" &&
    want "$out" "IR-ONE-SOURCE-SETTLED build=base at=v1same db=dispatch: dispatch holds none, so nothing to wait for" ||
    { echo "$out"; return 1; }
}

# Queues that never drain stop the caller once the bound (7,200 s) has passed, with the count still
# owed; each sleep moves the clock 600 s on here.
case_one_source_never_drains() {
  local out
  settle_env never-drains
  ONE_SOURCE_READS=(2) SLEEP_STEP=600
  out=$(one_source_settle base base-load; echo "the caller went on")
  [ $? = 1 ] && grep -qE "^IR-FAILED ONE-SOURCE build=base at=base-load: dispatch's one source queues, the seed's unread kinds and the untried file texts owe 2 after 720[0-2] s \(bound 7200 s\)$" <<< "$out" &&
    [[ $out != *ONE-SOURCE-SETTLED* && $out != *'the caller went on'* ]] && [ "$(wc -l < "$ROOT/sleeps")" = 12 ] ||
    { echo "$out" | tail -n 5; cat "$ROOT/sleeps"; return 1; }
}

# The restored copy's read (bound 0, database dispatch_seed): a copy that owes the drain stops the run
# at its first read, and one that owes none passes after three reads.
case_one_source_restored_copy() {
  local out
  settle_env restored
  ONE_SOURCE_READS=(7)
  out=$(one_source_settle base-template restored 0 dispatch_seed; echo "the caller went on")
  [ $? = 1 ] && grep -qE "^IR-FAILED ONE-SOURCE build=base-template at=restored: dispatch_seed's one source queues, the seed's unread kinds and the untried file texts owe 7 after [0-2] s \(bound 0 s\)$" <<< "$out" &&
    [[ $out != *'the caller went on'* ]] && [ ! -e "$ROOT/sleeps" ] || { echo "$out"; return 1; }
  ONE_SOURCE_READS=(0)
  out=$(one_source_settle base-template restored 0 dispatch_seed) &&
    grep -qE '^IR-ONE-SOURCE-SETTLED build=base-template at=restored db=dispatch_seed read 0 after 1[0-2] s$' <<< "$out" || { echo "$out"; return 1; }
}

# readiness_env NAME: lib.sh's block/window/text debt read (store_block_index_counts, with
# document_forms, document_index_owed and window_owed_count) under $WORK/NAME. q answers to_regclass
# of artifact_version_forms as FORMS (present, the default, or absent) says, refuses as Postgres does
# a statement that names that table where FORMS is absent, answers 7 to the unversioned read and 0
# to each of the six counts, and keeps each statement in q.log. The read's own bash gets q, ROOT and
# FORMS as store_block_index_counts gives it q.
readiness_env() {
  local f
  ROOT=$WORK/$1 P=IR PGBIN=$WORK/$1/pgbin LOADTEST_ROOT=$WORK/$1/lt FORMS=present
  export ROOT FORMS
  mkdir -p "$ROOT"
  eval "$(awk 'index($0, "say() {") == 1 { print; exit }' "$JOB/lib.sh")"
  eval "$(awk '!on && index($0, "fail() {") == 1 { print; on = 1; next } on { print; if ($0 == "}") exit }' "$JOB/lib.sh")"
  eval "$(grep '^readiness_budget() {' "$JOB/lib.sh")"
  for f in window_kind window_owed_count document_index_owed document_forms store_block_index_counts; do
    eval "$(sed -n "/^$f() {/,/^}/p" "$JOB/lib.sh")"
  done
  q() {
    printf '%s\n' "$2" >> "$ROOT/q.log"
    case $2 in
      *"to_regclass('public.artifact_version_forms')"*)
        if [ "$FORMS" = present ]; then echo t; else echo f; fi
        return 0
        ;;
    esac
    if [ "$FORMS" = absent ] && [[ $2 == *artifact_version_forms* ]]; then
      echo 'ERROR:  relation "public.artifact_version_forms" does not exist' >&2
      return 1
    fi
    case $2 in
      *refs_grammar_owed*) echo '0|0|0|0|0|0' ;;
      *document_block_versions*) echo 7 ;;
      *) return 1 ;;
    esac
  }
  pg_port() { :; }
}

# A database with no artifact_version_forms (c-v1-same's #6916 pair, 5ac82ddc and 2fce6370, predates
# it) is read with each document version one that holds markdown, as its block-index loop reads it:
# the budget's first read asks to_regclass once and prints DOCUMENT-FORMS absent, no statement names
# the table, and the next budget asks again.
case_readiness_forms_absent() {
  local out
  readiness_env absent
  FORMS=absent
  out=$(readiness_budget base 7200 && store_block_index_counts base unversioned && store_block_index_counts base &&
    store_block_index_counts base any &&
    echo "unversioned=$BLOCK_INDEX_UNVERSIONED counts=$BLOCK_INDEX_COUNTS any=$BLOCK_INDEX_ANY" &&
    readiness_budget head 7200 && store_block_index_counts head unversioned) || { echo "$out"; cat "$ROOT/q.log"; return 1; }
  want "$out" "IR-DOCUMENT-FORMS build=base db=dispatch artifact_version_forms absent" &&
    want "$out" "IR-DOCUMENT-FORMS build=head db=dispatch artifact_version_forms absent" &&
    want "$out" "unversioned=7 counts=0|0|0|0|0|0 any=0|0|0|0|0|0" &&
    [ "$(grep -c '^IR-DOCUMENT-FORMS ' <<< "$out")" = 2 ] &&
    [ "$(grep -c "to_regclass('public.artifact_version_forms')" "$ROOT/q.log")" = 2 ] &&
    [ "$(grep -c '^          and (v.markdown is not null)), 0)' "$ROOT/q.log")" = 4 ] || { echo "$out"; cat "$ROOT/q.log"; return 1; }
}

# A database that holds it is read with versions.IsDocument's predicate: markdown, or a form row
# with a text form.
case_readiness_forms_present() {
  local out
  readiness_env present
  out=$(readiness_budget base 7200 && store_block_index_counts base && echo "counts=$BLOCK_INDEX_COUNTS") ||
    { echo "$out"; cat "$ROOT/q.log"; return 1; }
  want "$out" "IR-DOCUMENT-FORMS build=base db=dispatch artifact_version_forms present" && want "$out" "counts=0|0|0|0|0|0" &&
    grep -qF 'where version_form.version_id = v.id and version_form.text_form is not null))), 0) <> 0)' "$ROOT/q.log" ||
    { echo "$out"; cat "$ROOT/q.log"; return 1; }
}

CASES=(two_warm_reads ten_warm_reads other_503_stops first_200 order warm_tsv warm_503_differs
  page_cache_order page_cache_both_sides page_cache_relation_missing settle_waits_for_fill settle_fill_never_ends
  one_source_waits one_source_absent one_source_never_drains one_source_restored_copy template_waits_for_drains
  readiness_prints_drains readiness_forms_absent readiness_forms_present)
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
