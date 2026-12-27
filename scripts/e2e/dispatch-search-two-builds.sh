#!/usr/bin/env bash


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
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

base_port=${SEARCH_TWO_BUILDS_BASE_PORT:-}
head_port=${SEARCH_TWO_BUILDS_HEAD_PORT:-}
envoy_port=${SEARCH_TWO_BUILDS_ENVOY_PORT:-}
call_seconds=30
two_builds_setup 'dispatch search two builds e2e' "$@"

answer_status=''
answer_body=''
fetch() {
  local out
  out=$(mktemp "$work/answer.XXXXXX")
  answer_status=$(printf 'Authorization: Bearer %s' "$agent_token" | curl -sS -o "$out" -w '%{http_code}' --max-time "$call_seconds" \
    -H @- "$1") || answer_status=000
  answer_body=$(cat "$out")
  rm -f "$out"
}

signal() {
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  printf '%s' "$1" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const answer = JSON.parse(data); console.log((answer.results ?? []).map((result) => `${result.kind} ${result.owner?.key ?? "-"}`).join("; ")); });'
}

new_issue() {
  local project=$1 title=$2 spec=$3 session=$4
  call POST /api/v1/issues \
    "{\"project\":\"$project\",\"title\":\"$title\",\"spec\":\"$spec\",\"actor\":{\"kind\":\"session\",\"id\":\"$session\"}}" |
    json_field key
}

coverage_reading=''
every_item_embedded() {
  local body
  body=$(printf 'Authorization: Bearer %s' "$agent_token" | curl -sS --max-time "$call_seconds" -H @- \
    "$head_url/api/v1/search/coverage") || return 1
  # shellcheck disable=SC2016 # the JavaScript below is bun's, not this shell's
  coverage_reading=$(printf '%s' "$body" | bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { const report = JSON.parse(data); const kinds = Object.entries(report.kinds ?? {}).map(([kind, counts]) => `${kind} ${counts.lacking}/${counts.items}`).join(", "); console.log(`lacking=${report.total.lacking} items=${report.total.items} (${kinds})`); });') || return 1
  [ "${coverage_reading%% *}" = lacking=0 ]
}
report_coverage() { note "the last coverage reading: ${coverage_reading:-none taken}"; }

prove_member() {
  local member=$1 query=$2 plain=$3 narrowed=$4
  local base_plain base_member head_results head_search head_plain code error

  fetch "$base_url/api/v1/search?$plain"
  [ "$answer_status" = 200 ] ||
    fail "the base build answered the unnarrowed search $answer_status: $answer_body"
  base_plain=$(signal "$answer_body") ||
    fail "could not read the base build's unnarrowed answer: $answer_body"
  fetch "$base_url/api/v1/search?$query"
  [ "$answer_status" = 200 ] ||
    fail "the base build answered GET /api/v1/search carrying $member $answer_status: $answer_body"
  base_member=$(signal "$answer_body") ||
    fail "could not read the base build's answer carrying $member: $answer_body"
  [ "$base_member" = "$base_plain" ] ||
    fail "the base build read $member after all: carrying it, it answered [$base_member], where its unnarrowed answer is [$base_plain]"
  [ "$base_member" != "$narrowed" ] ||
    fail "the base build answered $member narrowed, so this corpus tells the two builds apart on nothing: [$base_member]"
  note "case 1 GET /api/v1/search?$query on the base build: 200, [$base_member], its own unnarrowed answer"

  fetch "$base_url/api/v1/search/results?$query"
  [ "$answer_status" = 404 ] ||
    fail "the base build answered GET /api/v1/search/results carrying $member $answer_status, not 404: $answer_body"
  code=$(printf '%s' "$answer_body" | json_field code) ||
    fail "the base build's 404 for $member carries no code: $answer_body"
  error=$(printf '%s' "$answer_body" | json_field error) ||
    fail "the base build's 404 for $member carries no error: $answer_body"
  [ "$code" = NOT_FOUND ] ||
    fail "the base build's 404 for $member is code $code, not NOT_FOUND: $answer_body"
  [ "$error" = "no route for GET /api/v1/search/results" ] ||
    fail "the base build's 404 for $member says \"$error\", not \"no route for GET /api/v1/search/results\""
  note "case 2 GET /api/v1/search/results?$query on the base build: 404 $code \"$error\""

  fetch "$head_url/api/v1/search/results?$query"
  [ "$answer_status" = 200 ] ||
    fail "this build answered GET /api/v1/search/results carrying $member $answer_status: $answer_body"
  head_results=$(signal "$answer_body") ||
    fail "could not read this build's /results answer for $member: $answer_body"
  [ "$head_results" = "$narrowed" ] ||
    fail "this build answered GET /api/v1/search/results carrying $member [$head_results], want [$narrowed]"
  note "case 3 GET /api/v1/search/results?$query on this build: 200, [$head_results]"

  fetch "$head_url/api/v1/search?$query"
  [ "$answer_status" = 200 ] ||
    fail "this build answered GET /api/v1/search carrying $member $answer_status: $answer_body"
  head_search=$(signal "$answer_body") ||
    fail "could not read this build's /search answer for $member: $answer_body"
  [ "$head_search" = "$narrowed" ] ||
    fail "this build answered GET /api/v1/search carrying $member [$head_search], want the [$narrowed] it answers on /results"
  note "case 4 GET /api/v1/search?$query on this build: 200, [$head_search], the same answer"

  fetch "$head_url/api/v1/search?$plain"
  [ "$answer_status" = 200 ] ||
    fail "this build answered the unnarrowed search $answer_status: $answer_body"
  head_plain=$(signal "$answer_body") ||
    fail "could not read this build's unnarrowed answer: $answer_body"
  [ "$head_plain" != "$narrowed" ] ||
    fail "this build's unnarrowed answer is already [$head_plain], so $member changed nothing and the cases above prove nothing"
  note "control GET /api/v1/search?$plain on this build: 200, [$head_plain], which $member changed"
}

base_build_has_dev_embedder() {
  git -C "$root" show "$base_sha:packages/envoy/cmd/dispatch/embedder.go" 2>/dev/null |
    grep -q DISPATCH_DEV_EMBEDDER ||
    fail "the base build at $base_commit has no dev embedder (DISPATCH_DEV_EMBEDDER in packages/envoy/cmd/dispatch/embedder.go), so meaning search cannot run on both builds"
}

begin prerequisites
two_builds_prerequisites \
  "--base-commit is required: it names the commit the base build is built from, which for this proof is the release before the five narrowing members (legion-envoy-v29.47.1)" \
  base_build_has_dev_embedder
pass

begin build
two_builds_build dispatch-search-two-builds
pass

begin reset-database
two_builds_reset_database
pass

begin fake-envoy
two_builds_fake_envoy
pass

begin identity
two_builds_identity
pass

begin base-build
start_server base "$work/bin/dispatch-base" "$base_port" DISPATCH_DEV_EMBEDDER=1
await_start base "$base_pid" 120 "the base build to answer /healthz" \
  curl -fsS --max-time 2 "$base_url/healthz"
note "the base build serves $base_url on the schema it migrated"
pass

begin head-build
start_server head "$work/bin/dispatch-head" "$head_port" DISPATCH_DEV_EMBEDDER=1
await_start head "$head_pid" 120 "this build to answer /healthz" \
  curl -fsS --max-time 2 "$head_url/healthz"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build migrated the schema"
note "this build serves $head_url on the schema it migrated forward, beside the base build"
pass

begin seed
target_url=$head_url
actor='"actor":{"kind":"session","id":"alpha"}'
search_owner=search-owner@example.com
sign_in "$search_owner" || fail "this build did not sign $search_owner in"
assignee="\"default_assignee\":\"$search_owner\""
call POST /api/v1/projects "{\"key\":\"SRCH\",\"name\":\"Search\",$assignee,$actor}" >/dev/null ||
  fail "this build refused the project SRCH"
call POST /api/v1/projects "{\"key\":\"ALFA\",\"name\":\"Alfa\",$assignee,$actor}" >/dev/null ||
  fail "this build refused the project ALFA"
psql_env database_url -X -q -v ON_ERROR_STOP=1 \
  -c "update projects set next_number = 1042 where key in ('SRCH', 'ALFA')" >/dev/null ||
  fail "could not set both projects' next issue number"
twin_key=$(new_issue SRCH "Quadrant mount bracket 1042" "The quadrant mount bracket." alpha) ||
  fail "this build refused the SRCH twin"
other_twin_key=$(new_issue ALFA "Quadrant mount spare 1042" "The quadrant mount spare." alpha) ||
  fail "this build refused the ALFA twin"
[ "$twin_key" = SRCH-1042 ] && [ "$other_twin_key" = ALFA-1042 ] ||
  fail "the twins are $twin_key and $other_twin_key, not SRCH-1042 and ALFA-1042"
plate_key=$(new_issue SRCH "Astrolabe mounting plate" "The astrolabe mounting plate." alpha) ||
  fail "this build refused the astrolabe mounting plate"
ring_key=$(new_issue SRCH "Astrolabe bearing ring" "The astrolabe bearing ring." beta) ||
  fail "this build refused the astrolabe bearing ring"
call PATCH "/api/v1/issues/$ring_key" "{\"status\":\"in_progress\",\"actor\":{\"kind\":\"session\",\"id\":\"beta\"}}" >/dev/null ||
  fail "this build refused the status of $ring_key"
both_words_key=$(new_issue SRCH "Quasar drift survey" "The quasar drift survey." alpha) ||
  fail "this build refused the quasar drift survey"
one_word_key=$(new_issue SRCH "Quasar" "Quasar." alpha) ||
  fail "this build refused the one-word quasar issue"
file_name_key=$(new_issue SRCH "Rename quasar.go" "Rename quasar.go." alpha) ||
  fail "this build refused the quasar.go issue"
sleep 2
since_mark=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sleep 2
vane_key=$(new_issue SRCH "Astrolabe sight vane" "The astrolabe sight vane." beta) ||
  fail "this build refused the astrolabe sight vane"
note "the twins $twin_key and $other_twin_key, the astrolabe issues $plate_key (alpha), $ring_key (beta, in_progress) and $vane_key (written after $since_mark)"
note "the quasar issues $both_words_key (both words), $one_word_key (one word) and $file_name_key (the word inside quasar.go)"
pass

begin embedded
timeout_hook=report_coverage
until_true 180 "every seeded item to carry a vector from the dev embedder" every_item_embedded
timeout_hook=''
note "coverage: $coverage_reading"
pass

begin number_project
prove_member number_project "q=1042&number_project=SRCH" "q=1042" \
  "issue $twin_key; issue $other_twin_key"
pass

begin status
prove_member status "q=astrolabe&status=in_progress" "q=astrolabe" \
  "issue $ring_key; document $ring_key"
pass

begin author
prove_member author "q=astrolabe&author=alpha" "q=astrolabe" \
  "issue $plate_key; document $plate_key"
pass

begin updated_since
prove_member updated_since "q=astrolabe&updated_since=$since_mark" "q=astrolabe" \
  "issue $vane_key; document $vane_key"
pass

begin keywords_only
prove_member keywords_only "q=quasar%20drift&keywords_only=true" "q=quasar%20drift" \
  "issue $both_words_key; document $both_words_key; issue $one_word_key; document $one_word_key"
pass
run_end
