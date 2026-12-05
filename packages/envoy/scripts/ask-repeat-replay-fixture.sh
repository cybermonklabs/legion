#!/usr/bin/env bash
# Captures the fixtures of the ask repeat replay's export (ask-repeat-replay.sh) from a real
# Dispatch server, for TestAskRepeatCorpusReadsEachShape (internal/dispatch/askreplay) and
# TestAskRepeatReplayOfTheFixtureScoresAsItsLiveCheck (internal/dispatch/api): dispatch://INFRA-7188,
# plan Step 5. Every word it writes is synthetic; nothing here comes from a real project, since the
# repository is public.
#
#   LEGION_TEST_PG_DSN=<the pod's own Postgres> \
#     bash packages/envoy/scripts/ask-repeat-replay-fixture.sh \
#       packages/envoy/internal/dispatch/askreplay/testdata/shapes.jsonl [--binary <envoy-dispatch>]
#
# It builds envoy-dispatch from this checkout (or runs --binary) and starts it on a fresh database
# of LEGION_TEST_PG_DSN's server, which must be on loopback, with the start helpers of
# scripts/e2e/lib (held-port.py, port-file.sh, loopback-dsn.sh); the database is dropped on exit.
# It seeds project SHP with one record of each shape the plan's fixture list names, the shapes no
# route writes any more seeded in that database as the tests the plan names seed them, then runs
# the export against the server through the deployment's agent bearer, a credential that proves
# no author, and writes it to the path given. Beside it, it writes:
#   - shapes.fixture.json: what the fixture seeded (each shape's ids and the words of each item
#     reserved to its author), and the server's own past-time read of every exported ask, post and
#     document at each cut around each of its dated changes (Dispatch-As-Of-Absent among them), so
#     a test with no server holds the reader to what the server says was there;
#   - live_scores.json: the questions an agent session asked last, each with the live check's
#     outcome, candidates and scores (its near_copy_checks row).
# And it runs ask-repeat-scan-cost.sh against the same server, which must load the visible
# decisions.md documents alone; its lines are printed as they come.
#
# The replay reads the term statistics as the last pass before a trial counted them, one pass per
# searchterms.StatsInterval (ten minutes) of the replay's clock, at each multiple of it since the
# Unix epoch, as a server's leased loop serves one pass a period (duty's periodBoundary). Some
# shapes need such a pass inside a span of theirs and a trial after it, so the run crosses four of
# those boundaries in turn, and takes forty to sixty minutes. The reserved shapes are written
# after the last live statistics pass and before the last questions. The live pass counts even
# reserved rows, whose text the export cannot read. Writing them later lets the replay and live
# check count the same rows at that pass, while the export still checks the reserved shapes.
#
# stdout gets what it seeded, the export's and the scan's counts, and the live outcomes; its Go
# build reads the caller's environment: in an issue pod run it with GOCACHE=$TMPDIR/go-build
# GOGC=20 GOMAXPROCS=2 and nothing else compiling, or pass a built --binary.
set -euo pipefail

usage() {
  printf 'usage: LEGION_TEST_PG_DSN=<loopback Postgres> %s OUTPUT.jsonl [--binary <envoy-dispatch>]\n' "$0" >&2
  exit 2
}

output=""
binary=""
while (($# > 0)); do
  case "$1" in
    --binary) binary="${2:?}"; shift 2 ;;
    -h | --help | -*) usage ;;
    *)
      [[ -z "$output" ]] || usage
      output="$1"
      shift
      ;;
  esac
done
[[ -n "$output" && "$output" == *.jsonl ]] || usage
mkdir -p "$(dirname "$output")"
output_dir="$(cd "$(dirname "$output")" && pwd)"
output="$output_dir/$(basename "$output")"
readonly output output_dir
readonly sidecar="${output%.jsonl}.fixture.json"
readonly live_scores="$output_dir/live_scores.json"
: "${LEGION_TEST_PG_DSN:?LEGION_TEST_PG_DSN must name the Postgres of this pod; the run creates and drops a database there}"
for tool in curl jq psql python3; do
  command -v "$tool" >/dev/null || { printf '%s is required\n' "$tool" >&2; exit 1; }
done
if [[ -z "$binary" ]]; then
  command -v go >/dev/null || { printf 'go is required, or name a built envoy-dispatch with --binary\n' >&2; exit 1; }
fi
# psql reads these beside the DSN, and the loopback guard reads the DSN alone
# (scripts/e2e/lib/loopback-dsn.sh, require_loopback_dsn). DISPATCH_URL and DISPATCH_TOKEN_FILE
# would name a real server: the export and the scan are handed the scratch one.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE DISPATCH_URL DISPATCH_TOKEN_FILE

scripts_dir="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "${scripts_dir}/../../.." && pwd)"
readonly scripts_dir root
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/loopback-dsn.sh
. "${root}/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
. "${root}/scripts/e2e/lib/port-file.sh"

umask 077
workdir="$(mktemp -d "${TMPDIR:-/tmp}/ask-repeat-replay-fixture.XXXXXX")"
database="ask_repeat_fixture_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
readonly workdir database
database_created=""
server_pid=""
stop_server() {
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null && wait "$server_pid" 2>/dev/null
    server_pid=""
  fi
}
cleanup() {
  local status=$?
  set +e
  stop_server
  if [[ -n "$database_created" ]]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      printf 'could not drop database %s; drop it by hand\n' "$database" >&2
  fi
  rm -rf "$workdir"
  exit "$status"
}
trap cleanup EXIT
fail() {
  printf 'ask-repeat-replay-fixture: %s\n' "$*" >&2
  exit 1
}
note() { printf '%s\n' "$*"; }

database_url=""
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "the capture creates and drops a database there" ||
  fail "$database_url"
if [[ -z "$binary" ]]; then
  binary="$workdir/envoy-dispatch"
  (cd "${scripts_dir}/.." && go build -o "$binary" ./cmd/dispatch) || fail "envoy-dispatch did not build"
fi
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
  fail "could not create database $database on LEGION_TEST_PG_DSN's server"
database_created=1

# The deployment's agent bearer, in a token file the export reads and a header file curl reads, so
# it is on no command line. It proves no author (graphstore.ProvesAuthor), so every read through it
# answers nothing of an item reserved to its author.
od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$workdir/agent.token"
printf 'Authorization: Bearer %s\n' "$(cat "$workdir/agent.token")" >"$workdir/agent-auth"
mkdir "$workdir/home"

# start_server starts envoy-dispatch on the scratch database and waits for it to serve. It inherits
# nothing of this shell but PATH. held-port.py opens 127.0.0.1:0 and hands the socket over as
# DISPATCH_LISTEN_FD, so the port the kernel chose stays held until the server serves on it; it
# then runs as the server, so $! is the server's PID. xtrace is off while the line that holds the
# database URL, which carries the DSN's password, is expanded.
start_server() {
  local traced waited=0 port=""
  rm -f "$workdir/port"
  case $- in *x*) traced=1 ;; *) traced=0 ;; esac
  set +x
  env -i PATH="$PATH" HOME="$workdir/home" \
    DATABASE_URL="$database_url" \
    DISPATCH_AGENT_TOKEN="$(cat "$workdir/agent.token")" \
    DISPATCH_IDENTITY=header:X-Dispatch-User \
    DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_NATS_DISABLED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 \
    python3 "${root}/scripts/e2e/lib/held-port.py" exec --port-file "$workdir/port" \
    --fd-env DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
    -- "$binary" >>"$workdir/server.log" 2>&1 &
  server_pid=$!
  ((traced == 0)) || set -x
  read_port_file "$workdir/port" "$server_pid" port || waited=$?
  case $waited in
    0) ;;
    1) fail "the scratch server exited before its port was held; its log ends: $(tail -n 20 "$workdir/server.log")" ;;
    *) fail "no port was held for the scratch server within ${port_file_seconds} seconds" ;;
  esac
  scratch="http://127.0.0.1:${port}"
  # The held socket queues a request until the server serves it, so each poll is bounded.
  for _ in $(seq 1 300); do
    curl -fsS --max-time 2 "${scratch}/healthz" >/dev/null 2>&1 && return 0
    kill -0 "$server_pid" 2>/dev/null || fail "the scratch server exited; its log ends: $(tail -n 20 "$workdir/server.log")"
    sleep 1
  done
  fail "the scratch server did not serve"
}

# call METHOD PATH BODY WHO: one request to the scratch server's /api/v1 as WHO: `alice`, a person
# (the trusted identity header, a credential that proves her), or a session id, which the shared
# agent bearer sends with the body's actor. It prints the status and leaves the answer in
# $workdir/answer.
call() {
  local method="$1" path="$2" body="$3" who="$4" as
  if [[ "$who" == alice ]]; then
    as=(-H 'X-Dispatch-User: alice')
  else
    as=(-H "@$workdir/agent-auth")
    if [[ -n "$body" ]]; then
      body="$(jq -c --arg session "$who" '. + {actor: {kind: "session", id: $session}}' <<<"$body")"
    fi
  fi
  curl -sS --max-time 60 -X "$method" -o "$workdir/answer" -w '%{http_code}' "${as[@]}" \
    -H 'Content-Type: application/json' ${body:+--data-binary "$body"} "${scratch}/api/v1$path"
}

# expect STATUS METHOD PATH BODY WHO: call, ending the run unless the answer is STATUS; the
# answer stays in $workdir/answer.
expect() {
  local want="$1" got
  shift
  got="$(call "$@")"
  [[ "$got" == "$want" ]] || fail "$1 $2 as $4 answered $got, want $want: $(head -c 600 "$workdir/answer")"
}
answer() { jq -r "$1" "$workdir/answer"; }

# sql STATEMENT runs one statement on the scratch database (psql_env reads the URL from the
# variable it is named) and prints what it returns.
sql() { psql_env database_url -X -q -A -t -v ON_ERROR_STOP=1 -c "$1"; }

# ---- the shapes' writes ------------------------------------------------------------------------------
issue() { # issue TITLE [JSON fields]: an issue of SHP, filed by alice; prints its key
  local more="${2:-}"
  [[ -n "$more" ]] || more='{}'
  expect 201 POST /issues "$(jq -nc --arg title "$1" --argjson more "$more" '{project: "SHP", title: $title, force: true} + $more')" alice
  answer .key
}
ask() { # ask PATH QUESTION OPTIONS WHO: an ask created through the route PATH; prints its id
  expect 201 POST "$1" "$(jq -nc --arg q "$2" --argjson options "${3:-[]}" '{question: $q, options: $options, force: true}')" "$4"
  answer .id
}
reply() { # reply ASK SELECTED TEXT: alice answers the ask, a replaced answer named by its time
  local current edited answered body
  expect 200 GET "/asks/$1" "" alice
  edited="$(answer '.ask.edited_at')"
  answered="$(answer '.ask.answer.at // empty')"
  body="$(jq -nc --argjson selected "$2" --arg text "$3" --arg edited "$edited" --arg answered "$answered" \
    '{selected: $selected, expected_edited_at: (if $edited == "null" then null else $edited end)}
     + (if $text == "" then {} else {text: $text} end)
     + (if $answered == "" then {} else {expected_answer_at: $answered} end)')"
  current="$(call POST "/asks/$1/answer" "$body" alice)"
  [[ "$current" == 200 ]] || fail "answering ask $1 answered $current: $(head -c 400 "$workdir/answer")"
}
comment() { # comment PATH BODY WHO: prints the comment's id
  expect 201 POST "$1" "$(jq -nc --arg body "$2" '{body: $body}')" "$3"
  answer '.id // .comment.id'
}
upload() { # upload OWNER NAME CONTENT: a Markdown upload by alice; prints the artifact's id
  expect 201 POST "$1/artifacts" "$(jq -nc --arg name "$2" --arg content "$3" '{name: $name, content: $content}')" alice
  answer .artifact.id
}
edit_document() { # edit_document ARTIFACT OPS WHO
  expect 200 POST "/artifacts/$1/edits" "$(jq -nc --argjson ops "$2" '{ops: $ops}')" "$3"
}
reserve() { # reserve KIND ID: the store's node reserved to alice, its author, as the tests reserve it
  local moved
  moved="$(sql "with moved as (update graph_nodes set visibility = 'author'
      where kind = '$1' and id = '$2' and made_by->>'kind' = 'user' and made_by->>'id' = 'alice' returning 1)
    select count(*) from moved")"
  [[ "$moved" == 1 ]] || fail "the store holds no node $1 $2 made by alice to reserve"
}
# block_ask_of ISSUE BLOCK: the id of the ask settlement indexes from the block, once it has.
block_ask_of() {
  local found=""
  for _ in $(seq 1 60); do
    expect 200 GET "/issues/$1/asks?state=all" "" alice
    found="$(jq -r --arg block "$2" '[.[] | select(.block_id == $block) | .id] | first // empty' "$workdir/answer")"
    [[ -z "$found" ]] || { printf '%s' "$found"; return; }
    sleep 1
  done
  fail "no ask was indexed from block $2 of $1"
}
# settle ISSUE ARTIFACT MARKER: an edit that settlement must index, as the tests' settleDocument
# writes one, waited for: every live change before it has settled once it is indexed.
settle() {
  edit_document "$2" "$(jq -nc --arg marker "$3" \
    '[{op: "insert", after: "end", markdown: (":::ask{#" + $marker + " urgency=\"low\" multiple=\"false\"}\nMarker " + $marker + "?\n:::\n")}]')" alice
  block_ask_of "$1" "$3" >/dev/null
}
# block_id_of ARTIFACT TEXT: the established id of the one block of the live document whose text
# is TEXT.
block_id_of() {
  expect 200 GET "/artifacts/$1/text?blocks=true" "" alice
  jq -r --arg text "$2" '.markdown as $m | [.blocks[] | select(. as $b | $m[$b.from:$b.to] == $text)] |
    if length == 1 then .[0].id else error("\(length) blocks hold the text") end' "$workdir/answer" 2>/dev/null ||
    fail "no single block of $1 holds $2"
}
now() { date -u +%Y-%m-%dT%H:%M:%S.%6NZ; }

# The replay's clock: a statistics pass at each multiple of ten minutes since the epoch.
readonly pass_seconds=600
# past_boundary waits until five seconds past the next boundary and prints that boundary.
past_boundary() {
  local seconds next
  seconds=$(date -u +%s)
  next=$((seconds - seconds % pass_seconds + pass_seconds))
  note "waiting for the statistics pass at $(date -u -d "@$next" +%Y-%m-%dT%H:%M:%SZ)" >&2
  sleep $((next - seconds + 5))
  date -u -d "@$next" +%Y-%m-%dT%H:%M:%SZ
}
# phase_room SECONDS: waits past the next boundary unless SECONDS remain before it, so the phase
# that follows writes nothing across a boundary.
phase_room() {
  local seconds
  seconds=$(date -u +%s)
  ((pass_seconds - seconds % pass_seconds > $1)) || past_boundary >/dev/null
}
# cross_boundary waits past the next boundary, the pass a phase needs between its writes and the
# phase before, and records it in boundaries: the shapes' test finds each trial's pass among them.
cross_boundary() {
  local boundary
  boundary="$(past_boundary)"
  boundaries+=("$boundary")
  note "crossed the statistics pass at $boundary"
}
boundaries=()

started="$(now)"
start_server
note "server up; seeding project SHP"
expect 201 POST /projects '{"key":"SHP","name":"Shapes of the ask repeat replay"}' alice
expect 201 POST /projects '{"key":"OTH","name":"Another project"}' alice
phase_room 420

# ---- Phase A: every shape that needs no statistics pass ------------------------------------------
# The common word: quokka stands in many comments and in one answered ask alone, so a replay whose
# statistics left the comments out would score the last questions otherwise.
lanterns="$(issue 'Lantern hall upkeep')"
edited="$(ask "/issues/$lanterns/asks" 'Which wick length suits the brass lantern?' '[{"label":"Short"},{"label":"Long"}]' ses_fixture_a)"
expect 200 PATCH "/asks/$edited" '{"question":"Which wick length suits the brass hall lantern?","options":[{"label":"Short"},{"label":"Medium"}]}' ses_fixture_a
reply "$edited" '["Medium"]' 'Medium wick for the hall lanterns.'
choice_only="$(ask "/issues/$lanterns/asks" 'Should the courtyard gate close at nine?' '[{"label":"Yes"},{"label":"No"}]' ses_fixture_a)"
reply "$choice_only" '["Yes"]' ''
replaced="$(ask "/issues/$lanterns/asks" 'Which paint finish suits the stable doors?' '[{"label":"Matte"},{"label":"Gloss"}]' ses_fixture_a)"
reply "$replaced" '["Matte"]' 'Matte hides the scratches.'
reply "$replaced" '["Gloss"]' 'Gloss after all, it is easier to clean.'
resolved="$(ask "/issues/$lanterns/asks" 'Is the cellar inventory list complete?' '[]' ses_fixture_a)"
expect 200 POST "/asks/$resolved/resolve" '{"kind":"resolved","reason":"Settled in the inventory review."}' alice
declined="$(ask "/issues/$lanterns/asks" 'Can the orchard trees be pruned in May?' '[]' ses_fixture_a)"
expect 200 POST "/asks/$declined/decline" '{}' alice
expect 200 GET "/issues/$lanterns" "" alice
lantern_spec="$(answer .primary_artifact_id)"
expect 201 POST "/artifacts/$lantern_spec/approval-requests" '{}' ses_fixture_a
approval="$(answer .ask.id)"
quokka="$(ask "/issues/$lanterns/asks" 'Where should the quokka enclosure gate face?' '[]' ses_fixture_a)"
reply "$quokka" '[]' 'East, toward the morning sun.'
three_of_four="$(ask "/issues/$lanterns/asks" 'Does the harbour beacon glow amber?' '[]' ses_fixture_a)"
reply "$three_of_four" '[]' 'Yes, amber since the refit.'
exact_short="$(ask "/issues/$lanterns/asks" 'Reset the sundial?' '[]' ses_fixture_a)"
reply "$exact_short" '[]' 'Yes, set it to noon.'
# The weighted candidate: an answered ask holding three words no other item holds, which the last
# weighted question asks with quokka beside them. Its score is the share of the question's picked
# weight those three words carry, so it turns on quokka's: common in the comments, quokka weighs
# little and the question is refused at a score below 1, where a replay whose statistics left the
# comments out would weigh quokka as the rare word it is among the asks and score it lower.
weighted="$(ask "/issues/$lanterns/asks" 'Which saffron awning suits the sandstone kiosk?' '[]' ses_fixture_a)"
reply "$weighted" '[]' 'The saffron awning, stitched twice.'
visible_comment="$(comment "/issues/$lanterns/comments" 'The visible remark about quokka gardens.' alice)"
for word in burrows feeding grooming shade water hops; do
  comment "/issues/$lanterns/comments" "A note on quokka $word for the keepers." alice >/dev/null
done

# An answered block ask that settlement retracted, as a release before settlement left answered
# asks alone wrote it, then restored with its answer when its block came back.
ferries="$(issue 'Ferry convoy routes')"
expect 200 GET "/issues/$ferries" "" alice
ferry_spec="$(answer .primary_artifact_id)"
readonly ferry_block=':::ask{#ferry urgency="high" multiple="false"}
Which ferry crossing should the convoy take?

- North: Shorter wait
- South: Calmer water
:::
'
edit_document "$ferry_spec" "$(jq -nc --arg md "$ferry_block" '[{op: "insert", after: "end", markdown: $md}]')" alice
block_restored="$(block_ask_of "$ferries" ferry)"
reply "$block_restored" '["North"]' 'North, the wait matters more.'
edit_document "$ferry_spec" '[{"op":"delete","block":"ferry"}]' alice
settle "$ferries" "$ferry_spec" after-delete
sql "begin;
  update asks set state = 'resolved', answer = null,
    resolution = jsonb_build_object('kind', 'retracted', 'reason', 'removed from the document in version 3',
      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now())
  where id = '$block_restored';
  with prior as (
    select payload from events
    where payload->>'id' = '$block_restored' and type in ('ask.opened', 'ask.edited', 'ask.answered')
    order by id desc limit 1
  ), appended as (
    insert into events (issue_key, seq, type, actor, payload, notify)
    select '$ferries', (select last_seq from issues where key = '$ferries') + 1, 'ask.resolved',
      '{\"kind\":\"system\",\"id\":\"document-settlement\"}',
      prior.payload || jsonb_build_object('state', 'resolved', 'answer', null,
        'resolution', (select resolution from asks where id = '$block_restored')), false
    from prior
    returning seq, created_at
  )
  update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
  from appended where issues.key = '$ferries';
  commit;" >/dev/null
edit_document "$ferry_spec" "$(jq -nc --arg md "$ferry_block" '[{op: "insert", after: "end", markdown: $md}]')" alice
settle "$ferries" "$ferry_spec" after-restore
expect 200 GET "/asks/$block_restored" "" alice
[[ "$(answer .ask.state)" == answered ]] || fail "the block ask $block_restored was not restored with its answer"

# An answered ask on a project document, with a comment beside it.
handbook="$(upload /projects/SHP handbook.md $'# Handbook\n\nAn interim note about candles.\n')"
upload /projects/SHP handbook.md $'# Handbook\n\nThe lamp rules of the hall.\n' >/dev/null
on_document="$(ask "/artifacts/$handbook/asks" 'Which lamp oil does the handbook prescribe?' '[]' ses_fixture_a)"
reply "$on_document" '[]' 'Colza oil, filtered twice.'
comment "/artifacts/$handbook/comments" 'A note on the handbook lamp section.' alice >/dev/null

# An answered ask on a parent in another project, and a trial on its child in SHP.
tides="$(issue 'Tide tables' '{"project":"OTH"}')"
parent_ask="$(ask "/issues/$tides/asks" 'Which tide table governs the ferry?' '[]' ses_fixture_a)"
reply "$parent_ask" '[]' 'The spring tide table.'
child="$(issue 'Night ferry crossings')"
expect 200 PATCH "/issues/$child" "$(jq -nc --arg parent "$tides" '{parent: $parent}')" alice
child_trial="$(ask "/issues/$child/asks" 'Which tide table governs the night ferry crossing?' '[]' ses_fixture_a)"

# A block ask a session opens through a document write, answered before a later route ask.
bridges="$(issue 'Bridge maintenance')"
expect 200 GET "/issues/$bridges" "" alice
bridge_spec="$(answer .primary_artifact_id)"
edit_document "$bridge_spec" "$(jq -nc '[{op: "insert", after: "end", markdown: ":::ask{#bridge urgency=\"med\" multiple=\"false\"}\nWhich bridge paint colour lasts longest?\n\n- Grey: Hides rust\n- Green: Matches the park\n:::\n"}]')" ses_fixture_a
session_block="$(block_ask_of "$bridges" bridge)"
reply "$session_block" '["Grey"]' 'Grey, it hides the rust.'
after_session_block="$(ask "/issues/$bridges/asks" 'Which bridge paint colour lasts longest in salt air?' '[]' ses_fixture_a)"

# The visible answer that stands beside the reserved answer added in phase E.
bells="$(issue 'Chapel bells')"
visible_answered="$(ask "/issues/$bells/asks" 'Which bell rope length suits the chapel?' '[]' ses_fixture_a)"
reply "$visible_answered" '[]' 'Twelve feet of rope.'

# The export checks the blocks of a decisions.md's every version alone, and reads another document
# only at the statistics passes, as stored (ask-repeat-replay.sh), so each shape of a block check, a
# cut or a withheld count below is its issue's decisions.md, and the handbook, the specs and the
# file-then-Markdown plan are the documents read at the passes alone.
#
# A version an older renderer stored with blank lines this build's rendering does not keep.
renderer_issue="$(issue 'Renderer spellings')"
respelled="$(upload "/issues/$renderer_issue" decisions.md $'Intro.\n\n:::plan_task{#a steps="implementer"}\nBody of the respelled task.\n:::\n')"
sql "update artifact_versions set markdown = E'Intro.\\n\\n\\n\\n:::plan_task{#a steps=\"implementer\"}\\nBody of the respelled task.\\n:::\\n'
  where artifact_id = '$respelled' and number = 1" >/dev/null

# A version whose block read the text route refuses: a link reference definition, which this
# build's parser refuses, stored by another renderer version.
refused_issue="$(issue 'Refused version')"
refused_document="$(upload "/issues/$refused_issue" decisions.md $'# Notes\n\nFirst note about sextants.\n')"
upload "/issues/$refused_issue" decisions.md $'# Notes\n\nFirst note about sextants.\n\nSecond note about astrolabes.\n' >/dev/null
sql "update artifact_versions set markdown = '[spec]: https://example.com/spec' || E'\\n\\n' || markdown,
    renderer_version = 3 where artifact_id = '$refused_document' and number = 1" >/dev/null

# A typed block standing in a version the block index never recorded and in a later recorded one,
# beside one held only in the unrecorded version.
unrecorded_issue="$(issue 'Unrecorded versions')"
unrecorded="$(upload "/issues/$unrecorded_issue" decisions.md $'Tasks of the yard.\n')"
sql "insert into artifact_versions (artifact_id, number, markdown, authors)
  values ('$unrecorded', 2, E'Tasks of the yard.\\n\\n:::plan_task{#keep steps=\"implementer\"}\\nDo the yard work.\\n:::\\n\\n:::plan_task{#gone steps=\"implementer\"}\\nDo the yard work.\\n:::\\n',
    '[{\"kind\":\"user\",\"id\":\"alice\"}]')" >/dev/null
upload "/issues/$unrecorded_issue" decisions.md $'Tasks of the yard.\n\n:::plan_task{#keep steps="implementer"}\nDo the yard work.\n:::\n' >/dev/null
sql "delete from document_indexed_versions where artifact_id = '$unrecorded' and version = 2" >/dev/null

# A document two of whose versions share one time, as a ledger write can store them.
tied_issue="$(issue 'Tied versions')"
tied="$(upload "/issues/$tied_issue" decisions.md $'Ledger one about pelicans.\n')"
upload "/issues/$tied_issue" decisions.md $'Ledger two about cormorants.\n' >/dev/null
upload "/issues/$tied_issue" decisions.md $'Ledger three about albatrosses.\n' >/dev/null
sql "update artifact_versions set created_at = (select created_at from artifact_versions where artifact_id = '$tied' and number = 2)
  where artifact_id = '$tied' and number = 3" >/dev/null

# An earlier version holding two untyped blocks of one text, which no other version holds.
twins_issue="$(issue 'Twin paragraphs')"
twins="$(upload "/issues/$twins_issue" decisions.md $'Twins.\n\nRepeated twin sentence about kelp forests.\n\nRepeated twin sentence about kelp forests.\n')"
upload "/issues/$twins_issue" decisions.md $'Twins.\n\nA single different sentence.\n' >/dev/null

# A decisions.md renamed away from that name with no new version. A route refuses the name
# decisions.md to a document whose slug is not the role's, so the name is written as an older
# build left it, before the rename's event.
renamed_issue="$(issue 'Renamed decisions')"
renamed="$(upload "/issues/$renamed_issue" ledger.md $'## Renamed heading narwhal\n\nThe narwhal decision text.\n')"
sql "update artifacts set name = 'decisions.md' where id = '$renamed'" >/dev/null

# A document whose first version was a file and whose later version is Markdown.
file_issue="$(issue 'Plan once a file')"
readonly plan_file_text='The plan about gondolas, saved as a text file.'
file_document="$(sql "with document as (
    insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
    values ('$file_issue', 'SHP', 'plan-md', 'plan.md', 'file', '{\"kind\":\"user\",\"id\":\"alice\"}') returning id)
  insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
  select id, 1, convert_to('$plan_file_text', 'UTF8'), 'text/plain; charset=utf-8',
    octet_length(convert_to('$plan_file_text', 'UTF8')),
    encode(sha256(convert_to('$plan_file_text', 'UTF8')), 'hex'), '[{\"kind\":\"user\",\"id\":\"alice\"}]'
  from document returning artifact_id::text")"

# A decisions.md version holding two sections of one heading, each matching a later ask.
ferry_issue="$(issue 'Ferry timetable decisions')"
upload "/issues/$ferry_issue" decisions.md $'## Ferry schedule\n\nThe morning ferry leaves at seven from the north pier.\n\n## Ferry schedule\n\nThe evening ferry returns at nine to the south pier.\n' >/dev/null
ferry_morning="$(ask "/issues/$ferry_issue/asks" 'When does the morning ferry leave the north pier?' '[]' ses_fixture_a)"
ferry_evening="$(ask "/issues/$ferry_issue/asks" 'When does the evening ferry return to the south pier?' '[]' ses_fixture_a)"
# The renamed decisions.md's sections stood as items for the asks above; it is renamed away now.
expect 200 PATCH "/artifacts/$renamed" '{"name":"archive.md"}' alice

# A decisions.md with two versions and a `## Replaced` section.
replaced_issue="$(issue 'Replaced decisions')"
replaced_decisions="$(upload "/issues/$replaced_issue" decisions.md $'## Old choice osprey\n\nUse the osprey route.\n')"
upload "/issues/$replaced_issue" decisions.md $'## New choice heron\n\nUse the heron route.\n\n## Replaced\n\n### Old choice osprey\n\nUse the osprey route.\n' >/dev/null

# An ask whose opening event is gone, read through an edit; the same with two edits, A to B and B
# to C, of which only the second remains.
legacy_issue="$(issue 'Legacy asks')"
no_opening="$(ask "/issues/$legacy_issue/asks" 'What about the fox den?' '[]' ses_fixture_a)"
expect 200 PATCH "/asks/$no_opening" '{"question":"What about the fox den now?"}' ses_fixture_a
no_opening_two="$(ask "/issues/$legacy_issue/asks" 'What about the owl nest?' '[]' ses_fixture_a)"
expect 200 PATCH "/asks/$no_opening_two" '{"question":"What about the owl nest now?"}' ses_fixture_a
expect 200 PATCH "/asks/$no_opening_two" '{"question":"What about the owl nest today?"}' ses_fixture_a
sql "delete from events where type = 'ask.opened' and payload->>'id' in ('$no_opening', '$no_opening_two')" >/dev/null
sql "delete from events where id = (select min(id) from events where type = 'ask.edited' and payload->>'id' = '$no_opening_two')" >/dev/null

# A decided ask whose wording a restore changes with no event: the rewording a task of an earlier
# release wrote into its row with an ask.edited, which the boot's restoration
# (docs.Service.RestoreDecidedWordings) undoes; the server is started again for it.
barges="$(issue 'Barge sailings')"
restored_wording="$(ask "/issues/$barges/asks" 'Ship the barge on Monday?' '[{"label":"Yes","description":"Monday."},{"label":"No","description":"Later."}]' ses_fixture_a)"
reply "$restored_wording" '["Yes"]' ''
sql "begin;
  update asks set question = 'Ship the barge on Tuesday?',
    options = '[{\"label\":\"Tuesday\",\"description\":\"Ship it.\"},{\"label\":\"No\",\"description\":\"Later.\"}]', edited_at = now()
  where id = '$restored_wording';
  with prior as (
    select payload from events where payload->>'id' = '$restored_wording' and type = 'ask.answered' order by id desc limit 1
  ), appended as (
    insert into events (issue_key, seq, type, actor, payload, notify)
    select '$barges', (select last_seq from issues where key = '$barges') + 1, 'ask.edited',
      '{\"kind\":\"session\",\"id\":\"session-0123456789abcdef\"}',
      prior.payload || jsonb_build_object(
        'question', 'Ship the barge on Tuesday?',
        'options', '[{\"label\":\"Tuesday\",\"description\":\"Ship it.\"},{\"label\":\"No\",\"description\":\"Later.\"}]'::jsonb,
        'edited_at', now(), 'edited_by', '{\"kind\":\"session\",\"id\":\"session-0123456789abcdef\"}'::jsonb,
        'previous', jsonb_build_object('question', prior.payload->'question',
          'options', (select jsonb_agg(o - 'id' order by n) from jsonb_array_elements(prior.payload->'options') with ordinality as x(o, n)),
          'multiple', prior.payload->'multiple', 'urgency', prior.payload->'urgency')), false
    from prior
    returning seq, created_at
  )
  update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
  from appended where issues.key = '$barges';
  commit;" >/dev/null
stop_server
start_server
[[ "$(sql "select question from asks where id = '$restored_wording'")" == 'Ship the barge on Monday?' ]] ||
  fail "the boot did not restore the decided wording of $restored_wording"
note "phase A seeded"

# ---- Phase B: a pass inside the restored wording's span ------------------------------------------
cross_boundary
# The first pass saw a file, not these words.
upload "/issues/$file_issue" plan.md $'# Plan\n\nThe plan about canals as Markdown.\n' >/dev/null
reply "$restored_wording" '["No"]' 'Not on Monday after all.'
after_restored="$(ask "/issues/$barges/asks" 'Should the barge sail with a full crew?' '[]' ses_fixture_b)"
# repeated WORD: WORD and a space, 2,500 times: two of them pass what an event carries whole.
repeated() {
  local words=""
  for _ in $(seq 1 2500); do words+="$1 "; done
  printf '%s' "$words"
}
# A comment as an older build wrote it: its body longer than an event carries whole (body_truncated),
# edited once at that length; its history rows go in phase C.
long_body() { printf 'A long comment.\n\n%s\n\n%s' "$(repeated "$1")" "$(repeated "$1")"; }
cut_comment="$(comment "/issues/$lanterns/comments" "$(long_body gannet)" alice)"
expect 200 PATCH "/comments/$cut_comment" "$(jq -nc --arg body "$(long_body puffin)" '{body: $body}')" alice
note "phase B seeded"

# ---- Phase C: a pass inside the cut comment's span -----------------------------------------------
cross_boundary
expect 200 PATCH "/comments/$cut_comment" '{"body":"Cut short after the pass: cormorant."}' alice
sql "delete from post_body_history where comment_id = '$cut_comment'" >/dev/null
sql "update schema_migrations set applied_at = clock_timestamp() where version = 20261110224508" >/dev/null
unresolved_trial="$(ask "/issues/$lanterns/asks" 'Does the harbour beacon glow at dusk?' '[]' ses_fixture_c)"
# An issue message edited with a body too long for its event, whose history keeps each body an
# edit replaced; written once post_body_history began again above.
long_message() { printf 'The draft as edited before.\n\n%s\n\n%s' "$(repeated lagoon)" "$(repeated lagoon)"; }
expect 201 POST "/issues/$lanterns/messages" '{"body":"The draft as first written."}' alice
edited_message="$(answer '.id // .message.id')"
expect 200 PATCH "/messages/$edited_message" "$(jq -nc --arg body "$(long_message)" '{body: $body}')" alice
expect 200 PATCH "/messages/$edited_message" '{"body":"The draft as edited after."}' alice
note "phase C seeded"

# ---- Phase D: a pass with nothing unknown, then a post whose body is unknown, then a trial --------
cross_boundary
deleted_comment="$(comment "/issues/$lanterns/comments" 'A doomed remark about otters.' alice)"
resolved_trial="$(ask "/issues/$lanterns/asks" 'Should the lantern hall open on Sundays?' '[]' ses_fixture_d)"
expect 200 DELETE "/comments/$deleted_comment" "" alice
note "phase D seeded"

# ---- Phase E: the last questions, after the live server's own pass of the last period ------------
cross_boundary
last_boundary="${boundaries[-1]}"
for _ in $(seq 1 120); do
  served="$(sql "select coalesce(max(boundary), 'epoch') >= '$last_boundary'::timestamptz from duty_passes where lease = 'search-term-stats'")"
  [[ "$served" != t ]] || break
  sleep 5
done
[[ "$served" == t ]] || fail "the live server served no statistics pass of the period from $last_boundary"

# The last pass must not count these reserved shapes; the live picker would count rows the
# replay cannot read. Seed them now so the export can still check their visibility.
reserved_issue_title='Reserved issue about zebrafinch nests'
reserved_issue="$(issue "$reserved_issue_title")"
reserve issue "$reserved_issue"
reserved_question='Which okapi vault code is current?'
reserved_answer='The okapi code changed in spring.'
reserved_ask="$(ask "/issues/$bells/asks" "$reserved_question" '[]' alice)"
reply "$reserved_ask" '[]' "$reserved_answer"
reserve ask "$reserved_ask"
reserved_comment="$(comment "/issues/$lanterns/comments" 'The reserved remark about pangolin vaults.' alice)"
reserve comment "$reserved_comment"

reserved_decisions_issue="$(issue 'Reserved decisions')"
reserved_decisions_text=$'## Reserved tapir decision\n\nThe tapir paragraph of the reserved decision.\n'
upload "/issues/$reserved_decisions_issue" decisions.md "$reserved_decisions_text" >/dev/null
reserve artifact "$reserved_decisions_issue/decisions-md"
sections_issue="$(issue 'Lighthouse decisions')"
heading_b='## Beta heading walrus'
paragraph_b='Beta paragraph about walrus tusks.'
sections="$(upload "/issues/$sections_issue" decisions.md $'# Decisions\n\n## Alpha heading lighthouse\n\nAlpha paragraph about lighthouse lenses.\n\n'"$heading_b"$'\n\n'"$paragraph_b"$'\n\n## Gamma heading lighthouse keepers\n\nGamma paragraph about the keepers.\n')"
reserve block "$sections_issue/decisions-md#$(block_id_of "$sections" "$heading_b")"

: >"$workdir/last-questions.jsonl"
# The short question uses exact lexeme equality, which returns 1 without floating-point
# summation. Keep the original lantern repeat too. The last question asks the weighted
# candidate's three words with quokka beside them.
for question in 'Which way should the quokka enclosure fence face?' \
  'When does the morning ferry leave the north pier on Sundays?' \
  'Which wick length suits the brass hall lantern?' \
  'Reset the sundial?' \
  'Is the saffron sandstone kiosk for the quokka?'; do
  status="$(call POST "/issues/$lanterns/asks" "$(jq -nc --arg q "$question" '{question: $q}')" ses_fixture_last)"
  case $status in 201 | 409) ;; *) fail "a last question answered $status: $(head -c 400 "$workdir/answer")" ;; esac
  jq -c --arg q "$question" --argjson status "$status" '{question: $q, status: $status,
    refusal: (if $status == 409 then .candidates else null end), ask: (if $status == 201 then .id else null end)}' \
    "$workdir/answer" >>"$workdir/last-questions.jsonl"
done
expect 200 GET "/near-copy-checks?project=SHP&limit=1000" "" alice
jq -n --slurpfile asked "$workdir/last-questions.jsonl" --slurpfile checks "$workdir/answer" --arg boundary "$last_boundary" \
  --arg issue "$lanterns" '
  ($checks[0].checks | map(select(.kind == "ask" and .actor_id == "ses_fixture_last")) | sort_by(.created_at)) as $rows
  | if ($rows | length) != ($asked | length) then error("\($rows | length) checks for \($asked | length) questions") else . end
  | {project: "SHP", issue: $issue, session: "ses_fixture_last", statistics_pass: $boundary,
     questions: [range(0; $asked | length) as $i | $asked[$i] + {
       outcome: $rows[$i].outcome, refuse_score: $rows[$i].refuse_score, nudge_score: $rows[$i].nudge_score,
       read_stage: $rows[$i].read_stage, checked_at: $rows[$i].created_at,
       candidates: [$rows[$i].candidates[] | {key, kind, title, score}]}]}' >"$workdir/live_scores.json" ||
  fail "the live checks of the last questions could not be read"
note "last questions: $(jq -r '[.questions[] | "\(.outcome) (scores \(.candidates | map(.score | tostring) | join(", ")))"] | join("; ")' "$workdir/live_scores.json")"
jq -e '
  any(.questions[]; .question == "Which wick length suits the brass hall lantern?" and .outcome == "refused")
  and any(.questions[]; .question == "Reset the sundial?"
    and .outcome == "refused" and .candidates[0].score == 1)
  and any(.questions[]; .question == "Is the saffron sandstone kiosk for the quokka?"
    and .outcome == "refused" and .candidates[0].score > .refuse_score and .candidates[0].score < 1)
' "$workdir/live_scores.json" >/dev/null ||
  fail "the exact repeat must be refused at 1 and the quokka-weighted repeat strictly between the bar and 1"

# ---- the export and the server's own reads at each cut ---------------------------------------------
ended="$(now)"
# These rows exist at capture time, not within the replay's window. An ask and a post on an
# included issue must be skipped independently of the issue filter.
issue 'After-window fixture issue' >/dev/null
ask "/issues/$lanterns/asks" 'After-window fixture ask?' '[]' ses_fixture_last >/dev/null
comment "/issues/$lanterns/comments" 'After-window fixture comment.' alice >/dev/null
note "== export"
DISPATCH_URL="$scratch" DISPATCH_TOKEN_FILE="$workdir/agent.token" \
  bash "$scripts_dir/ask-repeat-replay.sh" SHP "$workdir/shapes.jsonl" --from "$started" --to "$ended"

# For each exported ask, post and document: the server's read at the cut just before each of its
# dated changes and at the change itself, through the same credential.
cat >"$workdir/cuts.py" <<'PY'
import datetime, json, sys, urllib.error, urllib.request

corpus, scratch, auth = sys.argv[1], sys.argv[2], open(sys.argv[3]).read().split(": ", 1)[1].strip()

def instant(text):
    return datetime.datetime.strptime(text, "%Y-%m-%dT%H:%M:%S.%fZ")

def text_of(moment):
    return moment.strftime("%Y-%m-%dT%H:%M:%S.%fZ")

def cuts_around(times):
    cuts = set()
    for at in times:
        moment = instant(at)
        cuts.add(text_of(moment - datetime.timedelta(microseconds=1)))
        cuts.add(at)
    return sorted(cuts)

def read(path, cut):
    request = urllib.request.Request(scratch + "/api/v1" + path + ("&" if "?" in path else "?") + "as_of=" + cut,
                                     headers={"Authorization": auth})
    try:
        with urllib.request.urlopen(request, timeout=60) as answer:
            absent = [p for p in (answer.headers.get("Dispatch-As-Of-Absent") or "").split(",") if p.strip()]
            return 200, json.load(answer), [p.strip() for p in absent]
    except urllib.error.HTTPError as refusal:
        return refusal.code, None, []

records = [json.loads(line) for line in open(corpus, encoding="utf-8")]
events = {}
for record in records:
    if record["record"] == "ask_event":
        events.setdefault(record["ask"], []).append(record["at"])
reads = []
for record in records:
    kind = record["record"]
    if kind == "ask":
        times = [record["created_at"]] + events.get(record["id"], [])
        for cut in cuts_around(times):
            status, body, absent = read("/asks/" + record["id"], cut)
            ask = (body or {}).get("ask") or {}
            answer = ask.get("answer")
            reads.append({"kind": "ask", "id": record["id"], "cut": cut, "status": status, "absent": absent,
                          "question": ask.get("question"), "options": [o.get("label") for o in ask.get("options") or []],
                          "state": ask.get("state"),
                          "answer": None if not answer else {"selected": answer.get("selected") or [], "text": answer.get("text")}})
    elif kind == "post":
        for cut in cuts_around([record["created_at"]] + [e["at"] for e in record["events"]]):
            status, body, absent = read("/%ss/%s" % (record["kind"], record["id"]), cut)
            post = (body or {}).get(record["kind"]) or {}
            reads.append({"kind": record["kind"], "id": record["id"], "cut": cut, "status": status, "absent": absent,
                          "body": post.get("body"), "deleted": post.get("deleted_at") is not None})
    elif kind == "document":
        times = [n["at"] for n in record["names"]] + [v["at"] for v in records
                                                       if v["record"] == "version" and v["document"] == record["id"]]
        for cut in cuts_around(times):
            status, body, absent = read("/artifacts/" + record["id"], cut)
            name = (body or {}).get("name")
            text_status, text, _ = read("/artifacts/%s/text" % record["id"], cut)
            reads.append({"kind": "document", "id": record["id"], "cut": cut, "status": status, "absent": absent,
                          "name": name, "text_status": text_status,
                          "version": (text or {}).get("version") if text_status == 200 else None})
json.dump(reads, sys.stdout, indent=1, sort_keys=True)
PY
python3 "$workdir/cuts.py" "$workdir/shapes.jsonl" "$scratch" "$workdir/agent-auth" >"$workdir/reads.json" ||
  fail "the server's reads at the cuts failed"

jq -n --slurpfile reads "$workdir/reads.json" --argjson boundaries "$(printf '%s\n' "${boundaries[@]}" | jq -R . | jq -s .)" \
  --arg lanterns "$lanterns" --arg ferries "$ferries" --arg tides "$tides" --arg child "$child" --arg bridges "$bridges" \
  --arg bells "$bells" --arg reserved_issue "$reserved_issue" --arg reserved_issue_title "$reserved_issue_title" \
  --arg sections_issue "$sections_issue" --arg reserved_decisions_issue "$reserved_decisions_issue" \
  --arg renamed_issue "$renamed_issue" --arg ferry_issue "$ferry_issue" --arg replaced_issue "$replaced_issue" \
  --arg legacy_issue "$legacy_issue" --arg barges "$barges" \
  --arg edited "$edited" --arg choice_only "$choice_only" --arg replaced "$replaced" --arg resolved "$resolved" \
  --arg declined "$declined" --arg approval "$approval" --arg quokka "$quokka" --arg three_of_four "$three_of_four" \
  --arg block_restored "$block_restored" --arg on_document "$on_document" --arg parent_ask "$parent_ask" \
  --arg child_trial "$child_trial" --arg session_block "$session_block" --arg after_session_block "$after_session_block" \
  --arg visible_answered "$visible_answered" --arg reserved_ask "$reserved_ask" \
  --arg ferry_morning "$ferry_morning" --arg ferry_evening "$ferry_evening" --arg no_opening "$no_opening" \
  --arg no_opening_two "$no_opening_two" --arg restored_wording "$restored_wording" --arg after_restored "$after_restored" \
  --arg unresolved_trial "$unresolved_trial" --arg resolved_trial "$resolved_trial" \
  --arg visible_comment "$visible_comment" --arg reserved_comment "$reserved_comment" --arg cut_comment "$cut_comment" \
  --arg deleted_comment "$deleted_comment" --arg edited_message "$edited_message" \
  --arg handbook "$handbook" --arg sections "$sections" --arg respelled "$respelled" \
  --arg refused_document "$refused_document" --arg unrecorded "$unrecorded" --arg tied "$tied" --arg twins "$twins" \
  --arg renamed "$renamed" --arg file_document "$file_document" --arg replaced_decisions "$replaced_decisions" \
  --arg reserved_question "$reserved_question" --arg reserved_answer "$reserved_answer" \
  --arg reserved_decisions_text "$reserved_decisions_text" --arg heading_b "$heading_b" --arg paragraph_b "$paragraph_b" '
  {project: "SHP", other_project: "OTH", statistics_passes: $boundaries,
   issues: {lanterns: $lanterns, ferries: $ferries, parent_in_other_project: $tides, child: $child, bridges: $bridges,
            bells: $bells, reserved: $reserved_issue, sections: $sections_issue, reserved_decisions: $reserved_decisions_issue,
            renamed: $renamed_issue, ferry_timetable: $ferry_issue, replaced_decisions: $replaced_issue,
            legacy: $legacy_issue, barges: $barges},
   asks: {edited_before_answer: $edited, choice_only: $choice_only, answer_replaced: $replaced, resolved: $resolved,
          declined: $declined, approval: $approval, common_word: $quokka, three_of_four: $three_of_four,
          block_retracted_and_restored: $block_restored, on_project_document: $on_document,
          on_parent_in_other_project: $parent_ask, child_trial: $child_trial, session_block: $session_block,
          after_session_block: $after_session_block, visible_beside_reserved: $visible_answered,
          reserved: $reserved_ask, ferry_morning: $ferry_morning, ferry_evening: $ferry_evening,
          no_opening: $no_opening, no_opening_two_edits: $no_opening_two, restored_wording: $restored_wording,
          after_restored_wording: $after_restored, unresolved_trial: $unresolved_trial, resolved_trial: $resolved_trial},
   posts: {visible_comment: $visible_comment, reserved_comment: $reserved_comment, cut_comment: $cut_comment,
           deleted_comment: $deleted_comment, edited_message: $edited_message},
   documents: {handbook: $handbook, sections: $sections, respelled: $respelled, refused: $refused_document,
               unrecorded: $unrecorded, tied: $tied, twins: $twins, renamed: $renamed, file_then_markdown: $file_document,
               replaced_decisions: $replaced_decisions},
   reserved_words: {issue_title: $reserved_issue_title, ask_question: $reserved_question, ask_answer: $reserved_answer,
                    comment: "The reserved remark about pangolin vaults.", decisions: $reserved_decisions_text,
                    heading_b: $heading_b, paragraph_b: $paragraph_b},
   reads: $reads[0]}' >"$workdir/sidecar.json"

# ---- the scan, against the same server --------------------------------------------------------------
note "== ask-repeat-scan-cost.sh against the fixture's server"
DISPATCH_URL="$scratch" DISPATCH_TOKEN_FILE="$workdir/agent.token" LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" \
  bash "$scripts_dir/ask-repeat-scan-cost.sh" SHP --binary "$binary"

install -m 644 "$workdir/shapes.jsonl" "$output"
install -m 644 "$workdir/sidecar.json" "$sidecar"
install -m 644 "$workdir/live_scores.json" "$live_scores"
note "wrote $output ($(wc -l <"$output") records), $sidecar ($(jq '.reads | length' "$sidecar") reads at cuts) and $live_scores"
