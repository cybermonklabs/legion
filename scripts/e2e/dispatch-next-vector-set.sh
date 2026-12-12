#!/usr/bin/env bash
# The live proof of RC4 of dispatch://INFRA-5538: a next vector set is configured while an older
# build still serves, it fills once that build has left, search moves to it by itself once it is
# whole, the closing setup answers from it with nothing embedded again, and only then is the old
# set dropped. Two real `envoy-dispatch` binaries run against one PostgreSQL — the base build,
# built from main at the branch point, and the build of this checkout — the way a rolling release
# serves both at once, and both embed through `loadgen stub-embed` (packages/envoy/loadtest), which
# stands in for Azure AI Foundry with three deployments of its own.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-next-vector-set.sh [--base-commit <rev>] [--capture]
#
# Needs: a commit of this repository's own history to build the base from, which it takes with
# `git archive`: by default the commit of main this checkout's branch point names
# (`git merge-base HEAD origin/main`), or the one --base-commit names. A CI checkout is shallow and
# carries none but its own head, so the proof is run by hand from a full checkout, with go, bun,
# curl, psql, git, tar, openssl and python3 (which the shared harness runs the loopback guard
# with) and a loopback PostgreSQL whose database already holds pgvector (DATABASE_URL). Past its
# builds a run takes about fifteen minutes, ten of them the closing build's wait for its coverage
# recheck, the one step that drops a set (identityRecheckInterval in
# packages/envoy/internal/dispatch/embedqueue/coverage.go), which no test setting shortens.
#
# DATABASE_URL must name a loopback host: the run empties its `public` schema and keeps the
# extensions it holds, so the base build migrates it from empty and this build migrates it
# forward. The ports are NEXT_VECTOR_SET_BASE_PORT (19091), NEXT_VECTOR_SET_HEAD_PORT (19092),
# NEXT_VECTOR_SET_ENVOY_PORT (19093) and NEXT_VECTOR_SET_STUB_PORT (19094), each refused when
# something already answers on it, so this proof and the two other two-builds proofs hold no port
# in common; running them at once still takes a database each. The work directory, under TMPDIR,
# holds the base tree, the binaries, the stub's key and certificate, every process's log and the
# answers the run read: removed when the run passes, kept and printed when it fails. --capture
# also writes the three coverage answers the run read into
# packages/envoy/internal/dispatch/api/testdata/ (search_coverage_next_set_filling.json,
# search_coverage_with_next_set.json and search_coverage_set_not_filled.json), which the readers'
# tests decode (packages/envoy/loadtest/seedfinish_test.go and
# scripts/dispatch/__tests__/meaning-search-check.test.ts).
#
# The harness — the argument, the prerequisites, the build of both binaries, the reset, the fake
# Envoy and the start of each server — is scripts/e2e/lib/two-builds.sh, which the two other
# two-builds proofs source too; what is below is this proof's own embedder, seed and cases.
#
# The stub serves embed-v-4-0, the current embedder's deployment, at 1,536 floats; embed-next, the
# next embedder's, at 1,024; and embed-probe, the probe's (below). Its key is generated for the run
# and reaches the stub and both builds as a file (-key-file, DISPATCH_AZURE_EMBED_KEY_FILE), and
# both builds trust its certificate through SSL_CERT_FILE. GET /calls on the stub answers how many
# batches it answered for each deployment, passages (document) apart from search queries (query).
#
# Which set a search read. The search answer names no vector set before INFRA-5536's search record
# (task 8 of the plan), so the run reads it three ways, each of which a search that read the other
# set fails. A request takes one snapshot of the sets before it embeds its query, and the snapshot
# names the embedder, the statement and the floor together, so the deployment the stub counts the
# search's one query call against is the set it read. The query is the text a set of one text
# version holds for one message's window, read from that set's own row (embeddings.text_snapshot
# for the current set, embedding_set_rows.text_snapshot for the next one): the stub's vector of a
# text is a hash of it, so the message comes back with its block_id, which only the meaning leg
# sets, from the set holding that exact text and from no other. The target is a message and not a
# comment because a search of the present reads no comment or document window by meaning
# (packages/envoy/cmd/dispatch/README.md, "Meaning search of the present reads no comment or
# document window"), so either set would answer a comment by its words alone. And the move itself
# is read from the coverage answer's last_move and from the row of embedding_set_moves. Each
# search before the move is judged only when the coverage answer read just before it and the one
# read just after it both carry no last_move, since a search the move committed under may read
# either set.
#
# A set of the new store gets its windows from this build's window arm alone, and that arm is part
# of the block index's leased pass, which one process runs in each 30 s period of the epoch: the
# one whose tick comes first in it (the duty lease `block-index`). A process ticks at its boot and
# a period after each tick. Where the base build ticks first, it runs the pass, writes the
# embeddings store's windows and clears windows_owed_at, and this build logs "leased pass skipped
# lease=block-index" at its own tick. The marks a set of the new store is owed its windows by
# (embedding_windows_owed) wait for this build's arm, so while the base build serves, a next set
# holds its issues' rows, which the issue triggers and the coverage pass write, and no window: it
# is not filled, and search does not move. In a deployment the next embedder is configured once
# the roll of this build has ended, and the marks wait for this build's arm as they wait here for
# the base build to leave. The proof starts the base build at the head of a period and this build
# about 18 s into one, and reads both builds' first ticks from their logs, so the base build's
# tick comes first in every period; base-serves and base-pass then judge the marks and the rows
# over the periods the base build's log shows it ran the pass, and fail where this build's log
# shows it ran one.
#
# The steps, each a check of its own:
#
#   seed               through the base build alone, with the current embedder (embed-v-4-0 at
#                      1,536, text version 1): a project, two issues with their specs, a document
#                      on an issue, a project document, a comment, an ask and a message on an
#                      issue, and a comment and an ask on the project document, all embedded.
#   probe-not-filled   this build, started alone beside the base build with a current embedder
#                      whose set is new (embed-probe at 1,024, text version 2), answers
#                      GET /api/v1/search/coverage 503 SEARCH_COVERAGE_NOT_FILLED: the answer a copy
#                      run of INFRA-5535 reads as "not yet". The probe stops, and its set, which no
#                      live process names any more, is dropped at the end with the old one.
#   next-set-filling   this build, with the current embedder and the next one (embed-next at
#                      1,024, text version 2, the DISPATCH_NEXT_* settings), answers the coverage
#                      route with `next`, not yet filled, and no `last_move`, and a search reads
#                      the current set.
#   live-writes        writes through both builds while both serve.
#   base-serves        over the base build's passes after those writes, every mark the next set
#                      was owed stays and the writes add more, the next set is not filled, and no
#                      move is recorded.
#   base-pass          the base build, restarted at the head of a period, runs its coverage pass
#                      (whose identity steps drop every vector of another identity in embeddings)
#                      and no row count of embedding_sets, embedding_set_rows,
#                      embedding_windows_owed or embedding_set_counts falls across it.
#   base-leaves        the base build stops.
#   move               searches on this build embed their query through embed-v-4-0 and find the
#                      message by the current set's text until `last_move` appears; the move is
#                      recorded once the next set covers every kind with nothing lacking, every
#                      write of both builds included.
#   after-move         searches on this build embed their query through embed-next and find the
#                      message by the text version 2 text alone.
#   closing-setup      this build, restarted with the current embedder set to the moved set's
#                      values (embed-next at 1,024, text version 2) and no next embedder, answers
#                      its first search from the moved set, and nothing is embedded again: the
#                      stub counts no passage batch more and no row of the moved set has a newer
#                      embedded_at. The old set still stands: only the closing build's coverage
#                      recheck drops it.
#   old-set-dropped    that recheck drops the old set (the embeddings table emptied) and the
#                      probe's, with nothing embedded again and search still answered from the
#                      moved set.
#
# The verdict is the last line, PASS or FAIL naming the check, and a non-zero exit on a failure.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# What lib/rig.sh, which lib/two-builds.sh sources, reads of its caller: start_process and
# await_start log under $evidence/logs.
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

base_port=${NEXT_VECTOR_SET_BASE_PORT:-19091}
head_port=${NEXT_VECTOR_SET_HEAD_PORT:-19092}
envoy_port=${NEXT_VECTOR_SET_ENVOY_PORT:-19093}
stub_port=${NEXT_VECTOR_SET_STUB_PORT:-19094}
call_seconds=30

# --capture is this proof's own; every other argument is the harness's (--base-commit).
capture=''
arguments=()
for argument in "$@"; do
  case "$argument" in
    --capture) capture=1 ;;
    *) arguments+=("$argument") ;;
  esac
done
# The base build is main at the branch point: the commit of main this checkout's history meets
# main at. A --base-commit given after it is the one the harness keeps.
branch_point=$(git -C "$root" merge-base HEAD refs/remotes/origin/main 2>/dev/null || true)
two_builds_setup 'dispatch next vector set e2e' ${branch_point:+--base-commit "$branch_point"} "${arguments[@]}"

current_deployment=embed-v-4-0
next_deployment=embed-next
probe_deployment=embed-probe
stub_url=https://127.0.0.1:$stub_port
# An Azure embedder's identity is azure:<endpoint host>/<deployment> (embed.AzureClient.Identity).
current_identity=azure:127.0.0.1:$stub_port/$current_deployment
next_identity=azure:127.0.0.1:$stub_port/$next_deployment
probe_identity=azure:127.0.0.1:$stub_port/$probe_deployment
testdata=$root/packages/envoy/internal/dispatch/api/testdata

# sql QUERY prints what one statement answers, unaligned and without headers.
sql() { psql "$database_url" -X -q -tA -v ON_ERROR_STOP=1 -c "$1"; }

# get URL [CURL ARGUMENT...] reads one GET as the agent bearer and sets answer_status and
# answer_body, whatever the status: a step here judges the status itself, and 503 is the answer
# one of them wants. The bearer reaches curl on standard input, in no command line.
answer_status=''
answer_body=''
get() {
  local out
  out=$(mktemp "$work/answer.XXXXXX")
  answer_status=$(printf 'Authorization: Bearer %s' "$agent_token" | curl -sS -o "$out" -w '%{http_code}' \
    --max-time "$call_seconds" -H @- "$@") || answer_status=000
  answer_body=$(cat "$out")
  rm -f "$out"
}

# json_value PATH prints the member PATH (names joined by dots) of the JSON on standard input: a
# string as itself, anything else as JSON. It fails, printing nothing, where the JSON holds no
# such member, and it never ends the run, so a poll may call it.
json_value() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { let value = JSON.parse(data); for (const name of process.argv[1].split(".")) { if (value === null || typeof value !== "object" || !(name in value)) process.exit(1); value = value[name]; } console.log(typeof value === "string" ? value : JSON.stringify(value)); });' "$1" 2>/dev/null
}

# has_member JSON PATH succeeds when JSON holds the member PATH.
has_member() { printf '%s' "$1" | json_value "$2" >/dev/null; }

# member JSON PATH prints the member PATH of JSON, and fails the check naming it where JSON holds
# none. A poll never calls it: a poll's output is discarded, and so would the failure's be.
member() {
  printf '%s' "$1" | json_value "$2" || fail "the answer holds no $2: $1"
}

# coverage_summary JSON prints one coverage answer as the line this proof logs: the current set's
# counts, the next set's where the answer has one, and the move's moment where it has one.
coverage_summary() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  printf '%s' "$1" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const a = JSON.parse(data); const c = (t) => `items=${t.items} current=${t.current} lacking=${t.lacking} failed=${t.failed}`; let line = `current ${a.identity} ${c(a.total)}`; if (a.next) line += `; next ${a.next.identity} v${a.next.text_version}/${a.next.size} filled=${a.next.filled} ${c(a.next.total)}`; line += a.last_move ? `; moved at ${a.last_move.moved_at}` : "; no move"; console.log(line); });'
}

# stub_calls prints the stub's counts, GET /calls, with the stub's key on standard input.
stub_calls() {
  printf 'api-key: %s' "$stub_key" | curl -sS --fail --max-time 10 --cacert "$work/stub-embed.pem" -H @- "$stub_url/calls"
}

# calls_delta BEFORE AFTER TYPE prints, for the stub's counts BEFORE and AFTER, each deployment
# whose batches of TYPE (document or query) changed as <deployment>:+<batches>, joined by commas,
# and nothing where none changed.
calls_delta() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'const [before, after, type] = [JSON.parse(process.argv[1]), JSON.parse(process.argv[2]), process.argv[3]]; const changed = Object.keys(after.deployments).sort().filter((name) => after.deployments[name][type].calls !== before.deployments[name][type].calls).map((name) => `${name}:+${after.deployments[name][type].calls - before.deployments[name][type].calls}`); console.log(changed.join(","));' "$1" "$2" "$3"
}

# judge_search MESSAGE prints how the search answer on standard input holds the message MESSAGE:
# `meaning` where a result of it carries a block_id, which only the meaning leg sets, `keyword`
# where one carries none, `absent` where none is of it; then the answer's degraded, `-` for none.
judge_search() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const answer = JSON.parse(data); const rows = (answer.results ?? []).filter((row) => row.kind === "message" && row.id === process.argv[1]); const found = rows.some((row) => row.block_id) ? "meaning" : rows.length > 0 ? "keyword" : "absent"; console.log(`${found} ${answer.degraded || "-"}`); });' "$1"
}

# search_via URL TEXT runs one search for TEXT on the build at URL and sets search_body (its
# answer, kept apart from answer_body, which the next read of the coverage route writes over),
# search_found (what judge_search reads of the target message), search_degraded and
# search_queried (calls_delta of the query batches the stub answered across it: the deployment
# that embedded its query). Where the search or a read of the stub fails it sets search_problem
# and fails, ending nothing, so a poll may call it.
search_body=''
search_found=''
search_degraded=''
search_queried=''
search_problem=''
search_via() {
  local before after judged
  search_problem="the stub embedder did not answer GET /calls"
  before=$(stub_calls) || return 1
  get "$1/api/v1/search" --get --data-urlencode "q=$2"
  search_body=$answer_body
  after=$(stub_calls) || return 1
  search_problem="GET /api/v1/search on $1 answered $answer_status: $search_body"
  [ "$answer_status" = 200 ] || return 1
  search_problem="could not read the search answer: $search_body"
  judged=$(printf '%s' "$search_body" | judge_search "$target_message") || return 1
  search_found=${judged% *}
  search_degraded=${judged#* }
  search_problem="could not compare the stub's counts"
  search_queried=$(calls_delta "$before" "$after" query) || return 1
  search_problem=''
}

# expect_search URL TEXT DEPLOYMENT FOUND WHAT runs search_via and fails the check unless the
# query went to DEPLOYMENT alone, once, the answer is not degraded, and the target message is held
# as FOUND, which is `meaning` (found by the meaning leg) or `not-meaning` (absent, or found by
# the keyword leg alone); WHAT names the search in the failure and the note.
expect_search() {
  search_via "$1" "$2" || fail "$5: $search_problem"
  [ "$search_degraded" = - ] || fail "$5 answered degraded ($search_degraded), so its meaning leg did not run: $answer_body"
  [ "$search_queried" = "$3:+1" ] ||
    fail "$5 embedded its query through [${search_queried:-no deployment}], want $3 alone, once"
  case "$4:$search_found" in
    meaning:meaning | not-meaning:keyword | not-meaning:absent) ;;
    *) fail "$5 holds the target message as $search_found, want $4: $answer_body" ;;
  esac
  note "$5: its query embedded through $3, the message $search_found"
}

# reads_current succeeds when the last search_via read the current set: one query batch through
# the current deployment, no degraded answer, and the message found by the meaning leg.
reads_current() {
  [ "$search_degraded" = - ] && [ "$search_queried" = "$current_deployment:+1" ] && [ "$search_found" = meaning ]
}

# read_coverage URL reads the coverage route of the build at URL into coverage_body, failing the
# check on any status but 200.
coverage_body=''
read_coverage() {
  get "$1/api/v1/search/coverage"
  [ "$answer_status" = 200 ] || fail "GET /api/v1/search/coverage on $1 answered $answer_status: $answer_body"
  coverage_body=$answer_body
}

# keep_answer NAME BODY writes BODY, as JSON of two-space indent, to the run's captured/NAME.json,
# which the capture step copies into testdata under --capture once every check has passed.
keep_answer() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  printf '%s' "$2" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { console.log(JSON.stringify(JSON.parse(data), null, 2)); });' >"$work/captured/$1.json" ||
    fail "could not write the answer $1: $2"
}

# The block index's leased pass runs in periods of 30 s, aligned to the epoch
# (duty.periodBoundary), each served by the first process whose tick falls in it; a process ticks
# at its boot and every 30 s after (duty.RunLeasedAfterEachPassOn). block_index_period is that
# length in milliseconds.
block_index_period=30000

# now_ms prints the wall clock in milliseconds of the epoch.
now_ms() { date +%s%3N; }

# wait_for_phase FROM TO waits until the wall clock stands FROM to TO seconds into a period of the
# block index's lease, which it reaches within one period.
wait_for_phase() {
  local phase
  while :; do
    phase=$(($(now_ms) % block_index_period))
    ((phase >= $1 * 1000 && phase < $2 * 1000)) && return 0
    sleep 0.1
  done
}

# block_index_ticks LOG OUTCOME prints the due moment, in milliseconds of the epoch, of each tick of
# the block index that the server log LOG records with OUTCOME, `ran` or `skipped`, one a line.
block_index_ticks() {
  local due
  grep -oE "leased pass $2\" lease=block-index due=[^ ]+" "$1" 2>/dev/null | sed 's/.*due=//' |
    while read -r due; do date -u -d "$due" +%s%3N; done
}

# first_block_index_tick LOG sets tick_at to the due of the first tick of the block index LOG
# records, ran or skipped, and fails, ending nothing, while it records none; a poll may call it.
tick_at=''
first_block_index_tick() {
  tick_at=$({ block_index_ticks "$1" ran; block_index_ticks "$1" skipped; } | sort -n | sed -n 1p)
  [ -n "$tick_at" ]
}

# ran_after LOG MOMENT succeeds when LOG records a block-index pass that ran at or after MOMENT,
# in milliseconds of the epoch.
ran_after() {
  local due
  for due in $(block_index_ticks "$1" ran); do
    ((due >= $2)) && return 0
  done
  return 1
}

# new_store_counts prints the row counts of the new store's tables, in the order
# embedding_sets, embedding_set_rows, embedding_windows_owed, embedding_set_counts, one line.
new_store_counts() {
  sql "select (select count(*) from embedding_sets) || ' ' || (select count(*) from embedding_set_rows) || ' ' || (select count(*) from embedding_windows_owed) || ' ' || (select count(*) from embedding_set_counts)"
}

# next_marks prints every mark the next set is owed its windows by, as its kind and its owner, one
# a line, in the byte order comm reads them in.
next_marks() {
  local marks
  marks=$(sql "select kind || ' ' || owner_key from embedding_windows_owed where set_id = $next_set") || return 1
  [ -z "$marks" ] || LC_ALL=C sort <<<"$marks"
}

# stub_port_free is this proof's own prerequisite: the stub's port, beside the harness's three.
stub_port_free() {
  local port
  if ! [[ "$stub_port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$stub_port" -gt 65535 ]; then
    fail "'$stub_port' is not a port"
  fi
  for port in "$base_port" "$head_port" "$envoy_port"; do
    [ "$stub_port" != "$port" ] || fail "the stub's port $stub_port is one of the builds' or the fake Envoy's"
  done
  ! port_answers "$stub_port" || fail "something already answers on 127.0.0.1:$stub_port"
}

begin prerequisites
two_builds_prerequisites \
  "--base-commit is required where this checkout's history does not meet refs/remotes/origin/main: it names the commit the base build is built from, main at the branch point" \
  stub_port_free
pass

begin build
two_builds_build dispatch-next-vector-set
go -C "$root/packages/envoy" build -o "$work/bin/loadgen" ./loadtest ||
  fail "this checkout's ./loadtest (loadgen, whose stub-embed stands in for Azure) did not build"
mkdir -p "$work/captured"
note "built loadgen from $root"
pass

begin reset-database
two_builds_reset_database
pass

begin fake-envoy
two_builds_fake_envoy
pass

two_builds_identity
# Every server process of the run embeds through the stub: the key form of Azure credential, read
# from the key file, and the stub's certificate as the one root it trusts. These name files of the
# work directory, which two_builds_build made.
embedder_env=(
  SSL_CERT_FILE="$work/stub-embed.pem"
  DISPATCH_EMBEDDER=azure
  DISPATCH_AZURE_EMBED_ENDPOINT="$stub_url"
  DISPATCH_AZURE_EMBED_KEY_FILE="$work/embed-key"
  DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000
)
current_env=("${embedder_env[@]}" DISPATCH_AZURE_EMBED_DEPLOYMENT="$current_deployment")
next_env=(
  DISPATCH_NEXT_EMBEDDER=azure
  DISPATCH_NEXT_AZURE_EMBED_ENDPOINT="$stub_url"
  DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT="$next_deployment"
  DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE=1000000
  DISPATCH_NEXT_EMBED_SIZE=1024
  DISPATCH_NEXT_EMBED_TEXT_VERSION=2
)
# The closing apply of INFRA-5542: the current embedder set to the moved set's values, and no next
# embedder.
closing_env=("${embedder_env[@]}" DISPATCH_AZURE_EMBED_DEPLOYMENT="$next_deployment" DISPATCH_EMBED_SIZE=1024 DISPATCH_EMBED_TEXT_VERSION=2)
# The probe's: a current embedder whose set is new, as a copy run's candidate is.
probe_env=("${embedder_env[@]}" DISPATCH_AZURE_EMBED_DEPLOYMENT="$probe_deployment" DISPATCH_EMBED_SIZE=1024 DISPATCH_EMBED_TEXT_VERSION=2)

begin stub-embed
stub_key=$(openssl rand -hex 24)
(
  umask 077
  printf '%s\n' "$stub_key" >"$work/embed-key"
)
start_process stub "$work/bin/loadgen" stub-embed -key-file "$work/embed-key" -listen "127.0.0.1:$stub_port" \
  -cert-out "$work/stub-embed.pem" -deployment "$current_deployment" -deployment "$next_deployment" \
  -deployment "$probe_deployment"
also_stop+=("$stub_pid")
await_start stub "$stub_pid" 60 "the stub embedder to answer GET /calls" stub_calls
note "the stub embedder serves $stub_url for $current_deployment, $next_deployment and $probe_deployment"
pass

begin base-build
# The base build starts at the head of a period of the block index's lease, so its tick, which
# comes at its boot and every period after, falls early in each period, and this build is started
# later in one (next-set-filling), so the base build's tick comes first in every period and the
# base build runs every pass while it serves (the header says why that matters).
wait_for_phase 0 1
start_server base "$work/bin/dispatch-base" "$base_port" "${current_env[@]}"
await_start base "$base_pid" 120 "the base build to answer /healthz" curl -fsS --max-time 2 "$base_url/healthz"
until_true 60 "the base build's first block-index tick" first_block_index_tick "$evidence/logs/base.log"
base_phase=$((tick_at % block_index_period))
((base_phase < 12000)) ||
  fail "the base build's first block-index tick fell ${base_phase} ms into its period, too late to leave this build a tick after it in every period"
note "the base build serves $base_url with $current_identity, on the schema it migrated; its block-index tick falls ${base_phase} ms into each period"
pass

begin seed
# Everything here is written through the base build, as the release before this one wrote it.
target_url=$base_url
actor='"actor":{"kind":"session","id":"alpha"}'
owner=next-set-owner@example.com
sign_in "$owner" || fail "the base build did not sign $owner in"
call POST /api/v1/projects "{\"key\":\"NVS\",\"name\":\"Next vector set\",\"default_assignee\":\"$owner\",$actor}" >/dev/null ||
  fail "the base build refused the project NVS"
# new_issue TITLE SPEC writes one issue of NVS through $target_url and prints its key.
new_issue() {
  call POST /api/v1/issues "{\"project\":\"NVS\",\"title\":\"$1\",\"spec\":\"$2\",$actor}" | json_field key
}
# write_on WHAT PATH BODY writes BODY to PATH through $target_url and prints the member WHAT of
# the answer (the new item's id).
write_on() {
  local answer
  answer=$(call POST "$2" "$3") || return 1
  member "$answer" "$1"
}
bench_key=$(new_issue "Astrolabe calibration bench" "The bench that calibrates each astrolabe before it ships.") ||
  fail "the base build refused the first issue"
mount_key=$(new_issue "Heliograph mirror mount" "A mount that holds the heliograph mirror steady in wind.") ||
  fail "the base build refused the second issue"
write_on id "/api/v1/issues/$bench_key/comments" "{\"body\":\"The gauge drifts by a degree after an hour on the bench.\",$actor}" >/dev/null ||
  fail "the base build refused the comment on $bench_key"
write_on artifact.id "/api/v1/issues/$bench_key/artifacts" "{\"name\":\"notes.md\",\"content\":\"# Bench notes\\n\\nThe sextant arm needs a new pivot before the next run.\",$actor}" >/dev/null ||
  fail "the base build refused the document on $bench_key"
write_on id "/api/v1/issues/$bench_key/asks" "{\"question\":\"Should the bench run its gauges warm or cold?\",$actor}" >/dev/null ||
  fail "the base build refused the ask on $bench_key"
# The message every search of this proof is judged by: one short body, one window, which text
# version 2 leads with its issue's key and title, so its text differs between the two sets. It is
# a message and not a comment since a search of the present reads a message's windows by meaning
# and no comment's (the header says so).
target_message=$(write_on id "/api/v1/issues/$bench_key/messages" "{\"body\":\"The zephyrine brass for the bench arrived from the quarry.\",$actor}") ||
  fail "the base build refused the message on $bench_key"
handbook=$(write_on artifact.id /api/v1/projects/NVS/artifacts "{\"name\":\"handbook.md\",\"content\":\"# Handbook\\n\\nEvery orrery is wound once a week.\",$actor}") ||
  fail "the base build refused the project document"
write_on id "/api/v1/artifacts/$handbook/comments" "{\"body\":\"The orrery key is kept in the top drawer.\",$actor}" >/dev/null ||
  fail "the base build refused the comment on the project document"
write_on id "/api/v1/artifacts/$handbook/asks" "{\"question\":\"Who winds the orrery when its keeper is away?\",$actor}" >/dev/null ||
  fail "the base build refused the ask on the project document"
note "issues $bench_key and $mount_key, a comment, a document, an ask and the message $target_message on $bench_key, and a project document with a comment and an ask"
# every_kind_embedded URL succeeds once the build at URL counts items of each of the five kinds
# this seed writes, with none lacking a vector and none failed, keeping the answer it read for
# the timeout hook. An item's windows are written by the block index's leased pass, not by the
# write, so the issues are counted, and embedded, before any window is. The answer is summarised
# where it is logged and not on every poll, which would start a bun for each one.
coverage_answer=''
every_kind_embedded() {
  get "$1/api/v1/search/coverage"
  [ "$answer_status" = 200 ] || return 1
  coverage_answer=$answer_body
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  printf '%s' "$answer_body" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const a = JSON.parse(data); const seeded = ["issue", "document_block", "comment_block", "message_block", "ask_part"]; process.exit(seeded.every((kind) => (a.kinds ?? {})[kind]?.items > 0) && a.total.lacking === 0 && a.total.failed === 0 ? 0 : 1); });'
}
report_coverage() {
  local reading='none taken'
  [ -z "$coverage_answer" ] || reading=$(coverage_summary "$coverage_answer")
  note "the last coverage reading: $reading"
}
timeout_hook=report_coverage
until_true 240 "the base build to write and embed every seeded item's windows" every_kind_embedded "$base_url"
timeout_hook=''
note "base build coverage: $(coverage_summary "$coverage_answer")"
# The current set's text for the target message's one window, which a search sends as its query.
target_window=$(sql "select id from embeddings where kind = 'message_block' and text_snapshot like '%zephyrine%'") ||
  fail "could not read the target message's window"
[ -n "$target_window" ] && [ "$(wc -l <<<"$target_window")" = 1 ] ||
  fail "the target message has [$target_window] as its windows in embeddings, want one"
current_text=$(sql "select text_snapshot from embeddings where kind = 'message_block' and id = '$target_window' and text_snapshot = btrim(text_snapshot) and length(text_snapshot) <= 1000") ||
  fail "could not read the target window's text"
[ -n "$current_text" ] || fail "the target window's text in embeddings is blank, padded or past a query's 1,000 characters"
note "the target window $target_window, at text version 1: ${current_text//$'\n'/ | }"
pass

begin probe-not-filled
# This build alone, beside the base build, with a current embedder whose set no catalog row holds:
# registration makes it a set of the new store, and while it is not filled the coverage route
# answers 503 SEARCH_COVERAGE_NOT_FILLED. It is not filled while the base build serves, since its
# windows wait for this build's window arm (the header says why). Its read starts before /healthz
# answers, so the first answer the build gives is the one read.
probe_reading=''
# probe_answer succeeds at the probe's first coverage answer that is not a refused connection, and
# keeps it: the 503, or an answer that says the set filled before it could be read. It succeeds
# too once the probe has exited, keeping that, so the step fails naming the exit at once.
probe_answer() {
  kill -0 "$probe_pid" 2>/dev/null || {
    probe_reading="exited: see $evidence/logs/probe.log"
    return 0
  }
  get "$head_url/api/v1/search/coverage"
  [ "$answer_status" != 000 ] || return 1
  probe_reading="$answer_status $answer_body"
}
# The probe is this build's binary on this build's port, under a name of its own, so its log is
# its own; the teardown stops it with the stub.
start_server probe "$work/bin/dispatch-head" "$head_port" "${probe_env[@]}"
also_stop+=("$probe_pid")
until_true 120 "the probe build's first coverage answer" probe_answer
[ "${probe_reading%% *}" = 503 ] ||
  fail "the probe build's first coverage answer is ${probe_reading%% *}, not 503 SEARCH_COVERAGE_NOT_FILLED: ${probe_reading#* }"
not_filled=${probe_reading#* }
[ "$(member "$not_filled" code)" = SEARCH_COVERAGE_NOT_FILLED ] ||
  fail "the probe build's 503 is not SEARCH_COVERAGE_NOT_FILLED: $not_filled"
note "the probe build's first coverage answer: 503 $not_filled"
keep_answer search_coverage_set_not_filled "$not_filled"
probe_set=$(sql "select id from embedding_sets where identity = '$probe_identity' and text_version = 2 and dropped_at is null") ||
  fail "could not read the probe's set"
[ -n "$probe_set" ] || fail "the catalog holds no live set of $probe_identity at text version 2"
stop_pid "$probe_pid"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when the probe migrated the schema"
note "the probe, set $probe_set of the new store, stopped"
pass

begin next-set-filling
# This build starts late in a period, so its block-index tick falls after the base build's in
# every period, which leaves each pass to the base build while it serves.
wait_for_phase 18 19
start_server head "$work/bin/dispatch-head" "$head_port" "${current_env[@]}" "${next_env[@]}"
await_start head "$head_pid" 120 "this build to answer /healthz" curl -fsS --max-time 2 "$head_url/healthz"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build started"
until_true 60 "this build's first block-index tick" first_block_index_tick "$evidence/logs/head.log"
head_phase=$((tick_at % block_index_period))
base_phase=$(($(block_index_ticks "$evidence/logs/base.log" ran | sort -n | sed -n '$p') % block_index_period))
((base_phase < head_phase)) ||
  fail "this build's block-index tick falls ${head_phase} ms into each period and the base build's ${base_phase} ms, so this build's would run first"
note "this build's block-index tick falls ${head_phase} ms into each period, after the base build's at ${base_phase} ms"
read_coverage "$head_url"
filling=$coverage_body
note "this build's first coverage answer: $(coverage_summary "$filling")"
[ "$(member "$filling" identity)" = "$current_identity" ] || fail "the coverage answer counts another current set than $current_identity: $filling"
has_member "$filling" next || fail "the coverage answer has no next though a next embedder is configured: $filling"
! has_member "$filling" last_move || fail "the coverage answer has a last_move before any move: $filling"
[ "$(member "$filling" next.identity)" = "$next_identity" ] && [ "$(member "$filling" next.text_version)" = 2 ] &&
  [ "$(member "$filling" next.size)" = 1024 ] || fail "the next set is not $next_identity at text version 2 and 1,024: $filling"
[ "$(member "$filling" next.filled)" = false ] || fail "the next set was filled at this build's first answer, so the fill was not read: $filling"
keep_answer search_coverage_next_set_filling "$filling"
current_set=$(sql "select id from embedding_sets where store = 'embeddings'") || fail "could not read the current set"
next_set=$(sql "select id from embedding_sets where identity = '$next_identity' and text_version = 2 and dropped_at is null") ||
  fail "could not read the next set"
[ -n "$current_set" ] && [ -n "$next_set" ] || fail "the catalog holds no row of the current set [$current_set] or of the next one [$next_set]"
note "the current set is $current_set (the embeddings store), the next set $next_set (the new store)"
# The next set's registration marked every owner it is owed the windows of; those marks wait for
# this build's window arm.
next_marked() { [ "$(sql "select marked_at is not null from embedding_sets where id = $next_set")" = t ]; }
until_true 60 "the next set's owners to be marked" next_marked
next_marks >"$work/marks-before" || fail "could not read the next set's marks"
note "the next set is owed its windows by $(wc -l <"$work/marks-before") marks"
# A search now reads the current set: its query goes to the current deployment, and it finds the
# message by the current set's text. It is judged only between two answers with no move.
read_coverage "$head_url"
! has_member "$coverage_body" last_move || fail "the move was recorded before a search could be read before it: $(coverage_summary "$coverage_body")"
search_via "$head_url" "$current_text" || fail "a search before the move: $search_problem"
read_coverage "$head_url"
! has_member "$coverage_body" last_move || fail "the move was recorded while the first search ran, so no search was read before it: $(coverage_summary "$coverage_body")"
reads_current ||
  fail "a search before the move embedded its query through [${search_queried:-nothing}] and holds the message as $search_found (degraded $search_degraded), want $current_deployment alone and meaning: $search_body"
note "before the move a search embeds its query through $current_deployment and finds the message by its text version 1 text"
pass

begin live-writes
# Writes through both builds while both serve, the next set still filling: the move reads each of
# them in the next set too, since it waits for the next set to hold every item the current one
# holds.
target_url=$base_url
late_key=$(new_issue "Sextant arm pivot" "The pivot the sextant arm turns on.") || fail "the base build refused an issue"
write_on id "/api/v1/issues/$mount_key/comments" "{\"body\":\"The mirror mount needs a wider base plate.\",$actor}" >/dev/null ||
  fail "the base build refused a comment on $mount_key"
target_url=$head_url
head_key=$(new_issue "Theodolite tripod" "The tripod the theodolite stands on in the field.") || fail "this build refused an issue"
write_on id "/api/v1/issues/$head_key/comments" "{\"body\":\"The tripod legs lock at three heights.\",$actor}" >/dev/null ||
  fail "this build refused a comment on $head_key"
write_on id "/api/v1/issues/$head_key/asks" "{\"question\":\"Should the tripod ship with spiked feet?\",$actor}" >/dev/null ||
  fail "this build refused an ask on $head_key"
write_on id "/api/v1/issues/$head_key/messages" "{\"body\":\"The theodolite case is on its way.\",$actor}" >/dev/null ||
  fail "this build refused a message on $head_key"
write_on artifact.id "/api/v1/issues/$head_key/artifacts" "{\"name\":\"field.md\",\"content\":\"# Field notes\\n\\nLevel the tripod before every reading.\",$actor}" >/dev/null ||
  fail "this build refused a document on $head_key"
note "$late_key and a comment on $mount_key through the base build; $head_key with a comment, an ask, a message and a document through this build"
writes_end=$(now_ms)
pass

begin base-serves
# While the base build serves it runs every block-index pass: it writes the embeddings store's
# windows of the writes above and clears their windows_owed_at, and the next set's marks, which
# its window arm does not know, stay, and grow by every owner the writes owed windows. So the next
# set is not filled and search does not move. This is read over the periods the base build's log
# shows it ran the pass, with this build's log showing it ran none.
until_true 90 "a block-index pass of the base build after the writes" ran_after "$evidence/logs/base.log" "$writes_end"
next_marks >"$work/marks-after" || fail "could not read the next set's marks"
[ -z "$(block_index_ticks "$evidence/logs/head.log" ran)" ] ||
  fail "this build ran a block-index pass while the base build served, so the marks were not left to the base build's passes alone"
gone=$(LC_ALL=C comm -23 "$work/marks-before" "$work/marks-after")
[ -z "$gone" ] || fail "the base build's passes took away marks of the next set: ${gone//$'\n'/, }"
before_marks=$(wc -l <"$work/marks-before")
after_marks=$(wc -l <"$work/marks-after")
((after_marks > before_marks)) ||
  fail "the writes owed the next set no more marks: $before_marks before them, $after_marks after the base build's pass"
read_coverage "$head_url"
! has_member "$coverage_body" last_move || fail "search moved while the base build served: $(coverage_summary "$coverage_body")"
[ "$(member "$coverage_body" next.filled)" = false ] || fail "the next set was filled while the base build served: $coverage_body"
[ "$(sql "select count(*) from embedding_set_moves")" = 0 ] || fail "embedding_set_moves holds a move while the base build served"
note "the base build's passes left the next set's $before_marks marks and the writes added $((after_marks - before_marks)): $(coverage_summary "$coverage_body")"
pass

begin base-pass
# The base build's coverage pass deletes no row of the new store's tables: its identity steps
# (dropForeignVectors) drop every vector of another identity in embeddings, and no table of the
# new store is among them. The base build restarts, as a pod of an earlier release does during a
# roll, at the head of a period, so its boot pass runs before this build's tick of that period,
# and its tick stays first in every period after.
counts_before=$(new_store_counts) || fail "could not count the new store's rows"
# The message a pass that ran to its end logs, with the quote that closes it: the pass also logs
# `coverage pass failed; it runs again later` and `coverage pass report failed`, and a run that
# counted either as a pass would read the rows while the pass that is awaited had not run.
coverage_pass='msg="dispatch embedqueue: coverage pass"'
passes_before=$(grep -cF "$coverage_pass" "$evidence/logs/base.log" || true)
wait_for_phase 0 1
stop_pid "$base_pid"
start_server base "$work/bin/dispatch-base" "$base_port" "${current_env[@]}"
await_start base "$base_pid" 120 "the base build to answer /healthz again" curl -fsS --max-time 2 "$base_url/healthz"
base_passed() { (($(grep -cF "$coverage_pass" "$evidence/logs/base.log" || true) > passes_before)); }
until_true 60 "the restarted base build's coverage pass" base_passed
counts_after=$(new_store_counts) || fail "could not count the new store's rows"
[ -z "$(block_index_ticks "$evidence/logs/head.log" ran)" ] ||
  fail "this build ran a block-index pass around the base build's coverage pass, whose window arm deletes rows of the new store itself"
read -r -a before <<<"$counts_before"
read -r -a after <<<"$counts_after"
tables=(embedding_sets embedding_set_rows embedding_windows_owed embedding_set_counts)
for i in 0 1 2 3; do
  ((after[i] >= before[i])) ||
    fail "the base build's coverage pass took rows from ${tables[i]}: ${before[i]} before it, ${after[i]} after"
done
base_pass_line=$(grep -F "$coverage_pass" "$evidence/logs/base.log" | sed -n '$p')
note "the base build's coverage pass: ${base_pass_line#*msg=}"
note "the new store's rows (embedding_sets, embedding_set_rows, embedding_windows_owed, embedding_set_counts): $counts_before before it, $counts_after after"
pass

begin base-leaves
# The next set as it stands while the base build serves, and then the base build leaves, as the
# last pod of the release before this one does once the roll ends.
read_coverage "$head_url"
note "while the base build serves: $(coverage_summary "$coverage_body")"
stop_pid "$base_pid"
# no_base_build succeeds once no live process is a build before the vector sets' column: its row
# names the embeddings store (a null vector_set_ids), which keeps the old set.
no_base_build() {
  [ "$(sql "select count(*) from server_processes where vector_set_ids is null and heartbeat_at > now() - interval '15 seconds'")" = 0 ]
}
until_true 60 "the base build's row to leave the live processes" no_base_build
note "the base build has left"
pass

begin move
# The move is recorded once the next set is filled and covers every kind with nothing lacking.
# Once the base build has left, this build's block-index pass writes the next set's windows and
# deletes its marks, the queue embeds them, and the counts' next fold records the set filled and
# the move; its boot pass already recorded that it holds a row of every issue. Until the coverage
# answer carries last_move, each search judged between two answers with no move reads the current
# set.
deadline=$((SECONDS + 300))
beat=0
searches=1
while :; do
  read_coverage "$head_url"
  has_member "$coverage_body" last_move && break
  if ((SECONDS - beat >= 60)); then
    beat=$SECONDS
    note "filling: $(coverage_summary "$coverage_body")"
  fi
  ((SECONDS < deadline)) || fail "no move within 300 s: $(coverage_summary "$coverage_body")"
  search_via "$head_url" "$current_text" || fail "a search before the move: $search_problem"
  read_coverage "$head_url"
  if ! has_member "$coverage_body" last_move; then
    reads_current ||
      fail "a search before the move embedded its query through [${search_queried:-nothing}] and holds the message as $search_found (degraded $search_degraded), want $current_deployment alone and meaning: $search_body"
    searches=$((searches + 1))
  fi
  sleep 5
done
moved=$coverage_body
note "moved: $(coverage_summary "$moved")"
note "$searches searches before the move each read the current set"
has_member "$moved" next || fail "the answer after the move has no next, though the next embedder is still configured: $moved"
[ "$(member "$moved" identity)" = "$current_identity" ] || fail "after the move the answer's own fields count another set than the configured current one: $moved"
[ "$(member "$moved" next.filled)" = true ] && [ "$(member "$moved" next.total.lacking)" = 0 ] ||
  fail "the move was recorded with the next set not filled or lacking: $moved"
[ "$(member "$moved" last_move.from.identity)" = "$current_identity" ] && [ "$(member "$moved" last_move.from.text_version)" = 1 ] &&
  [ "$(member "$moved" last_move.to.identity)" = "$next_identity" ] && [ "$(member "$moved" last_move.to.text_version)" = 2 ] ||
  fail "last_move does not name the move from $current_identity at version 1 to $next_identity at version 2: $moved"
[ "$(member "$moved" last_move.to_lacking)" = 0 ] || fail "the move was recorded with items lacking: $moved"
(($(member "$moved" last_move.to_failed) <= $(member "$moved" last_move.from_failed))) ||
  fail "the move was recorded with more items failed in the next set than in the current one: $moved"
# shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
short=$(printf '%s' "$moved" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const a = JSON.parse(data); const short = Object.entries(a.kinds).filter(([kind, counts]) => (a.next.kinds[kind]?.items ?? 0) < counts.items).map(([kind]) => kind); console.log(short.join(",")); });') ||
  fail "could not compare the two sets' kinds: $moved"
[ -z "$short" ] || fail "the next set holds fewer items than the current one of [$short] at the move: $moved"
recorded=$(sql "select from_set_id || ' ' || to_set_id from embedding_set_moves") || fail "could not read embedding_set_moves"
[ "$recorded" = "$current_set $next_set" ] || fail "embedding_set_moves holds [$recorded], want the one move $current_set $next_set"
keep_answer search_coverage_with_next_set "$moved"
pass

begin after-move
# The next set's text for the target message's window: the same window id, at text version 2,
# which names the message's issue.
next_text=$(sql "select text_snapshot from embedding_set_rows where set_id = $next_set and kind = 'message_block' and id = '$target_window' and embedding is not null and text_snapshot = btrim(text_snapshot) and length(text_snapshot) <= 1000") ||
  fail "could not read the target window's text in the next set"
[ -n "$next_text" ] || fail "the next set holds no embedded row of the target window $target_window that a query can send"
[ "$next_text" != "$current_text" ] || fail "the next set holds the target window at the current set's text: $next_text"
[[ "$next_text" == *"$bench_key"* ]] || fail "the target window's text version 2 text does not name its issue $bench_key: $next_text"
note "the target window at text version 2: ${next_text//$'\n'/ | }"
# reads_next succeeds at a search that embedded its query through the next deployment alone and
# found the message by the next set's text: the state this build reads again on the move's
# notification.
reads_next() {
  search_via "$head_url" "$next_text" &&
    [ "$search_degraded" = - ] && [ "$search_queried" = "$next_deployment:+1" ] && [ "$search_found" = meaning ]
}
until_true 60 "a search on this build to read the next set" reads_next
expect_search "$head_url" "$next_text" "$next_deployment" meaning "a search for the text version 2 text on this build"
expect_search "$head_url" "$current_text" "$next_deployment" not-meaning "a search for the text version 1 text on this build"
expect_search "$head_url" "$next_text" "$next_deployment" meaning "a second search for the text version 2 text on this build"
pass

begin closing-setup
calls_before=$(stub_calls) || fail "the stub embedder did not answer GET /calls"
closing_moment=$(sql "select now()") || fail "could not read the database's clock"
stop_pid "$head_pid"
# The closing build is this build's binary on this build's port, under a name of its own, so its
# log is its own; the teardown stops it with the stub.
start_server closing "$work/bin/dispatch-head" "$head_port" "${closing_env[@]}"
also_stop+=("$closing_pid")
await_start closing "$closing_pid" 120 "this build with the closing setup to answer /healthz" curl -fsS --max-time 2 "$head_url/healthz"
expect_search "$head_url" "$next_text" "$next_deployment" meaning "the first search of the closing setup"
read_coverage "$head_url"
note "closing setup: $(coverage_summary "$coverage_body")"
[ "$(member "$coverage_body" identity)" = "$next_identity" ] || fail "the closing setup counts another set than the moved one: $coverage_body"
! has_member "$coverage_body" next || fail "the closing setup answers a next set, with no next embedder configured: $coverage_body"
has_member "$coverage_body" last_move || fail "the closing setup answers no last_move: $coverage_body"
[ "$(member "$coverage_body" total.lacking)" = 0 ] && [ "$(member "$coverage_body" total.failed)" = 0 ] ||
  fail "the moved set lacks or has failed items under the closing setup: $coverage_body"
# The boot pass of the closing build runs at once; twenty seconds is past it, and any batch it
# sent would be counted by now.
sleep 20
calls_after=$(stub_calls) || fail "the stub embedder did not answer GET /calls"
embedded=$(calls_delta "$calls_before" "$calls_after" document) || fail "could not compare the stub's counts"
[ -z "$embedded" ] || fail "the closing setup embedded passages again: [$embedded]"
again=$(sql "select count(*) from embedding_set_rows where set_id = $next_set and embedded_at > '$closing_moment'") ||
  fail "could not read the moved set's rows"
[ "$again" = 0 ] || fail "$again rows of the moved set were embedded again under the closing setup"
stands=$(sql "select (select dropped_at is null from embedding_sets where id = $current_set) and exists (select 1 from embeddings)") ||
  fail "could not read the old set"
[ "$stands" = t ] || fail "the old set was dropped before the closing build's coverage recheck"
note "no passage embedded again, and the old set still stands"
pass

begin old-set-dropped
# old_sets_dropped succeeds once the old set and the probe's are dropped and their rows are gone.
# The poll runs that one query; the reading the note and the timeout hook print is read once,
# where it is printed, since a poll of up to 900 s would otherwise open a connection for it
# twice a second.
old_sets_dropped() {
  [ "$(sql "select (select dropped_at is not null from embedding_sets where id = $current_set) and (select dropped_at is not null from embedding_sets where id = $probe_set) and not exists (select 1 from embeddings) and not exists (select 1 from embedding_set_rows where set_id = $probe_set)")" = t ]
}
drop_reading() {
  sql "select (select count(*) from embeddings) || ' rows in embeddings, the old set dropped ' || (select coalesce(dropped_at::text, 'no') from embedding_sets where id = $current_set) || ', ' || (select count(*) from embedding_set_rows where set_id = $probe_set) || ' rows of the probe set, dropped ' || (select coalesce(dropped_at::text, 'no') from embedding_sets where id = $probe_set)" ||
    printf 'none taken\n'
}
report_drop() { note "the last reading: $(drop_reading)"; }
timeout_hook=report_drop
until_true 900 "the closing build's coverage recheck to drop the old set and the probe's" old_sets_dropped
timeout_hook=''
note "dropped: $(drop_reading)"
history=$(sql "select count(*) from embedding_sets where id in ($current_set, $probe_set)") || fail "could not read the catalog"
[ "$history" = 2 ] || fail "the catalog keeps $history of the two dropped sets' rows, want both as history"
expect_search "$head_url" "$next_text" "$next_deployment" meaning "a search after the drop"
read_coverage "$head_url"
[ "$(member "$coverage_body" identity)" = "$next_identity" ] && [ "$(member "$coverage_body" total.lacking)" = 0 ] ||
  fail "after the drop the moved set is not whole: $coverage_body"
calls_after=$(stub_calls) || fail "the stub embedder did not answer GET /calls"
embedded=$(calls_delta "$calls_before" "$calls_after" document) || fail "could not compare the stub's counts"
[ -z "$embedded" ] || fail "passages were embedded again after the closing setup: [$embedded]"
again=$(sql "select count(*) from embedding_set_rows where set_id = $next_set and embedded_at > '$closing_moment'") ||
  fail "could not read the moved set's rows"
[ "$again" = 0 ] || fail "$again rows of the moved set were embedded again after the closing setup"
note "after the drop: $(coverage_summary "$coverage_body"), no passage embedded again"
pass

begin capture
if [ -n "$capture" ]; then
  for answer in search_coverage_next_set_filling search_coverage_with_next_set search_coverage_set_not_filled; do
    cp "$work/captured/$answer.json" "$testdata/$answer.json" || fail "could not write $testdata/$answer.json"
    note "captured $testdata/$answer.json"
  done
else
  note "the three answers are in $work/captured until the run ends; --capture writes them to $testdata"
fi
pass
run_end
