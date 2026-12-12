#!/usr/bin/env bash
# Holds the two writers of a direct message to one stored copy across releases, and records the
# exchange they leave on the stream (dispatch://INFRA-8590/spec R4 and R7; the checks
# shared-rules-v-onecopy and shared-rules-v-kept of its verification):
#
#   bash packages/envoy/scripts/onecopy-scenario.sh --production-dispatch <commit> [--capture]
#   bash packages/envoy/scripts/onecopy-scenario.sh --capture --tree <commit>
#   bash packages/envoy/scripts/onecopy-scenario.sh --compare <before capture> <after capture>
#
# The two writers are the listener's send route (POST /v1/messages/send, as Dispatch calls it, source
# dispatch, Dispatch's principal) and Dispatch's own queued copy of a send that found no live session
# (queueForUnknownSession in internal/dispatch/api, through a bus client as its AgentPublisher). Each
# runs in a test binary of its own, from a scratch copy of packages/envoy (git archive of the
# commit, as build-dispatch-build.sh takes one) into which the script copies its test file from
# scripts/testdata/onecopy, so nothing here is in the listener's own test closure and the tracked
# tree is never written. Every binary talks to one nats-server this script starts
# (internal/testnats/cmd/natsd, built from this checkout), whose stream the first binary makes with
# its tree's own configuration.
#
# --production-dispatch <commit> runs the One copy table of INFRA-8590's plan at this checkout's
# HEAD, against the Dispatch build of <commit> (the org.opencontainers.image.revision of the
# production pin agent-infra-dispatch:envoyImage): rows 1 to 4 put the head's listener send naming
# project INFRA and a queued copy (the head's, then that build's) to one session under one key, in
# both orders, and each must leave one stored copy, every publish under
# ForwardMsgID(dedupe key, LegacyAgentSubject(session)), and the second answer the duplicate
# verdict. Row 5, the control, runs both orders against that build with the head's listener rebuilt
# with its publication id taken from the converted subject (a go overlay of internal/bus/nats.go),
# and must store two copies: the check it runs then fails, as it must.
#
# --capture --tree <commit> runs the legacy rows at <commit> alone, a listener send naming no
# project and the queued copy in both orders, and prints the stream they leave. --capture prints,
# on one line that starts `CAPTURE `, every attempt's answer and publishes, every stored message's
# subject, headers and data, the stream's identity before and after the rows and each consumer's
# filter and positions, as JSON. --compare reads two such captures and says whether they are equal
# but for the values a run varies (the fields `varying` below names, held equal by their shape).
#
# Exit status: 0 for ONE COPY and EQUAL, 1 for NOT ONE COPY, DIFFERENT or a run that failed, 2 for
# a usage error, which reads and builds nothing. A run builds several test binaries: run it in a
# builds Job, not in a shared pod.
# shellcheck disable=SC2016 # each $name in a single-quoted jq program is jq's variable
set -euo pipefail

usage() {
  printf 'usage: %s --production-dispatch <commit> [--capture]\n       %s --capture --tree <commit>\n       %s --compare <before capture> <after capture>\n' "$0" "$0" "$0" >&2
  exit 2
}

fail() {
  printf 'onecopy-scenario: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'onecopy-scenario: %s\n' "$*" >&2
}

production=
tree=
capture=
compare=()
while (($# > 0)); do
  case "$1" in
  --production-dispatch)
    (($# >= 2)) && [[ -n "$2" && -z "$production" ]] || usage
    production=$2
    shift 2
    ;;
  --tree)
    (($# >= 2)) && [[ -n "$2" && -z "$tree" ]] || usage
    tree=$2
    shift 2
    ;;
  --capture)
    [[ -z "$capture" ]] || usage
    capture=1
    shift
    ;;
  --compare)
    (($# >= 3)) && [[ -n "$2" && -n "$3" ]] && ((${#compare[@]} == 0)) || usage
    compare=("$2" "$3")
    shift 3
    ;;
  *) usage ;;
  esac
done
if ((${#compare[@]} > 0)); then
  [[ -z "$production" && -z "$tree" && -z "$capture" ]] || usage
elif [[ -n "$production" ]]; then
  [[ -z "$tree" ]] || usage
else
  [[ -n "$tree" && -n "$capture" ]] || usage
fi

command -v jq >/dev/null || fail "the command jq is necessary. Install it and run this script again."

# The fields a run varies, each held equal by its shape alone: the ids and the time an envelope is
# minted with (contracts.MessageEnvelope), the time the listener last saw the target
# (listenerwire.SendResponse.LastSeen), the envelope id Dispatch's queued copy answers, and, in
# capture.stream, the stream's identity, which each run's new stream is made with. A stored
# message's data is compared twice: as the JSON it holds, which a diff reads field by field, and as
# its bytes with each such value of the envelope's own replaced (bytes), which an escape or a
# space a decode would hide changes.
readonly normalize='
def varying: "event_id", "source_event_id", "trace_id", "issued_at", "last_seen", "envelope_id";
def shape: if (type == "string" and . != "") or type == "number" then "<varies>" else . end;
def norm: walk(if type == "object" then with_entries(if (.key | IN(varying)) then .value |= shape else . end) else . end);
def bytes: reduce varying as $k (.; gsub("\"\($k)\":\"[^\"]+\""; "\"\($k)\":\"<varies>\"") | gsub("\"\($k)\":[0-9]+"; "\"\($k)\":<varies>"));
{
  registered: .setup.registered,
  rows: [.rows[] | {row, expect, first: (.first | norm), second: (.second | norm)}],
  stream: {
    stream_id: (.stream.stream_id | shape),
    messages: [.stream.messages[] | .bytes = (.data | bytes) | .data |= (fromjson | norm)],
    consumers: .stream.consumers
  }
}'

if ((${#compare[@]} > 0)); then
  for file in "${compare[@]}"; do
    [[ -f "$file" && -r "$file" ]] || fail "$file is not a file this script can read."
    jq -e '(.setup.stream_id | type) == "string" and (.rows | type) == "array" and (.stream.messages | type) == "array" and (.stream.consumers | type) == "array"' "$file" >/dev/null 2>&1 ||
      fail "$file is no capture of this script: give the JSON of a CAPTURE line."
    jq -e '.setup.stream_id != "" and .setup.stream_id == .stream.stream_id' "$file" >/dev/null ||
      fail "the stream's identity moved within the run $file records: $(jq -r '"\(.setup.stream_id) before the rows, \(.stream.stream_id) after them"' "$file")."
  done
  before=$(jq "$normalize" "${compare[0]}") || fail "${compare[0]} could not be read as a capture."
  after=$(jq "$normalize" "${compare[1]}") || fail "${compare[1]} could not be read as a capture."
  if [[ "$before" == "$after" ]]; then
    printf 'EQUAL: every answer, publish, stored subject, header and data, and every consumer and its positions, but for the values a run varies, each of the same shape; the stream kept its identity through each run\n'
    exit 0
  fi
  diff -u --label "${compare[0]}" --label "${compare[1]}" <(printf '%s\n' "$before") <(printf '%s\n' "$after") || true
  printf 'DIFFERENT: the two captures differ where a run varies nothing (above)\n'
  exit 1
fi

for command in git tar go; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly templates=$root/packages/envoy/scripts/testdata/onecopy
readonly listener_template=cmd/listener/onecopy_scenario_test.go
readonly dispatch_template=internal/dispatch/api/onecopy_scenario_test.go
readonly project=INFRA

# resolve <commit> prints the full sha of commit. A builds Job's clone holds little beyond the ref
# it tests, so a full sha the checkout lacks is fetched from origin first.
resolve() {
  local sha
  if sha=$(git -C "$root" rev-parse --verify --quiet "$1^{commit}"); then
    printf '%s\n' "$sha"
    return
  fi
  [[ "$1" =~ ^[0-9a-f]{40}$ ]] ||
    fail "$1 is not a commit of $root. Give its full sha, which this script fetches from origin, or fetch it and run this script again."
  note "fetching $1 from origin"
  git -C "$root" fetch --quiet --no-tags --depth=1 origin "$1" >&2 || fail "$1 could not be fetched from origin."
  git -C "$root" rev-parse --verify --quiet "$1^{commit}" || fail "$1 is not a commit of origin."
}

# release prints the legion-envoy-v* tags at sha, or "no release tag".
release() {
  local tags
  tags=$(git -C "$root" tag --points-at "$1" --list 'legion-envoy-v*' | paste -sd ' ' -)
  printf '%s\n' "${tags:-no release tag}"
}

if [[ -n "$production" ]]; then
  code_sha=$(resolve HEAD)
  production_sha=$(resolve "$production")
  printf 'head %s\n' "$code_sha"
  printf 'production Dispatch build %s (%s)\n' "$production_sha" "$(release "$production_sha")"
  rows=(
    "1 head-listener head-dispatch one"
    "2 head-dispatch head-listener one"
    "3 production-dispatch head-listener one"
    "4 head-listener production-dispatch one"
    "5a control-listener production-dispatch two"
    "5b production-dispatch control-listener two"
  )
else
  code_sha=$(resolve "$tree")
  production_sha=
  printf 'tree %s (%s)\n' "$code_sha" "$(release "$code_sha")"
  rows=(
    "L1 tree-listener tree-dispatch one"
    "L2 tree-dispatch tree-listener one"
  )
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/onecopy-scenario.XXXXXX")
readonly work
nats_pid=
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  if [[ -n "$nats_pid" ]]; then
    kill "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
mkdir -- "$work/bin" "$work/out"

# extract <name> <sha> <template>... puts packages/envoy of sha in $work/<name>, with each template
# copied into it from scripts/testdata/onecopy.
extract() {
  local name=$1 sha=$2 template module
  shift 2
  mkdir -- "$work/$name"
  git -C "$root" archive "$sha" packages/envoy | tar -x -C "$work/$name" ||
    fail "the archive of packages/envoy at $sha did not extract into $work/$name."
  module=$work/$name/packages/envoy
  for template in "$@"; do
    [[ ! -e "$module/$template" ]] || fail "$sha already has $template, which this script copies from $templates."
    cp -- "$templates/$template" "$module/$template"
  done
}

# build <binary> <name> <package> [go test flag]... builds the test binary of package in the tree
# $work/<name> with that tree's own module (GOWORK=off) and toolchain (GOTOOLCHAIN=auto).
build() {
  local binary=$1 name=$2 package=$3
  shift 3
  note "building $binary from $package of $name"
  (cd -- "$work/$name/packages/envoy" && GOWORK=off GOTOOLCHAIN=auto go test -c -o "$work/bin/$binary" "$@" "./$package") ||
    fail "the test binary of $package did not build in $name."
}

# run_test <out> <name> <package> <binary> <test> [VAR=value]... runs test alone, in its package's
# directory of the tree $work/<name>, against this run's server, and fails with its log unless it
# passes and writes its result to <out>.
run_test() {
  local out=$1 dir=$work/$2/packages/envoy/$3 binary=$4 test=$5
  shift 5
  # storetest makes its template database on the server DISPATCH_TEST_DATABASE_URL names before any
  # test runs, and no test here opens a database.
  if ! (cd -- "$dir" && env -u DISPATCH_TEST_DATABASE_URL -u BROKER_TEST_DATABASE_URL \
    ONECOPY_NATS_URL="$nats_url" ONECOPY_OUT="$out" "$@" \
    "$work/bin/$binary" -test.run "^${test}\$" -test.count=1 -test.timeout=10m -test.v) >"$out.log" 2>&1 ||
    [[ ! -s "$out" ]]; then
    cat -- "$out.log" >&2
    fail "$test of $binary failed."
  fi
}

extract code "$code_sha" "$listener_template" "$dispatch_template"
build listener.test code cmd/listener
build dispatch.test code internal/dispatch/api
if [[ -n "$production" ]]; then
  extract production "$production_sha" "$dispatch_template"
  build dispatch-production.test production internal/dispatch/api
  # The control: the head's listener with its publication id taken from the subject it stores on,
  # the converted one for a send naming a project, in place of that subject's old form.
  readonly id_line='return ForwardMsgID(item.DedupeKey, publicationSubject(item.Topic))'
  nats_go=$work/code/packages/envoy/internal/bus/nats.go
  [[ "$(grep -cF -- "$id_line" "$nats_go")" == 1 ]] ||
    fail "the control's edit does not apply: the head's internal/bus/nats.go does not hold \`$id_line\` once."
  mkdir -- "$work/control"
  source_text=$(<"$nats_go")
  printf '%s\n' "${source_text/"$id_line"/return ForwardMsgID(item.DedupeKey, item.Topic)}" >"$work/control/nats.go"
  jq -n --arg from "$nats_go" --arg to "$work/control/nats.go" '{Replace: {($from): $to}}' >"$work/control/overlay.json"
  build listener-control.test code cmd/listener -overlay "$work/control/overlay.json"
fi
note "building natsd from $root"
(cd -- "$root/packages/envoy" && go build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd) || fail "natsd did not build."

# describe <writer> prints what one attempt of writer is.
describe() {
  case "$1" in
  head-listener) printf "the head's listener send naming project %s" "$project" ;;
  control-listener) printf "the control's listener send naming project %s, its id from the converted subject" "$project" ;;
  head-dispatch) printf "the head's Dispatch queued copy" ;;
  production-dispatch) printf "the production Dispatch build's queued copy" ;;
  tree-listener) printf "the listener send of %s naming no project" "${code_sha:0:12}" ;;
  tree-dispatch) printf "the Dispatch queued copy of %s" "${code_sha:0:12}" ;;
  esac
}

# attempt <out> <writer> <target> <key> runs one attempt of writer for the session target under key.
attempt() {
  local out=$1 writer=$2 session=(ONECOPY_TARGET="$3" ONECOPY_KEY="$4")
  case "$writer" in
  head-listener) run_test "$out" code cmd/listener listener.test TestOnecopyListenerSend "${session[@]}" ONECOPY_PROJECT="$project" ;;
  control-listener) run_test "$out" code cmd/listener listener-control.test TestOnecopyListenerSend "${session[@]}" ONECOPY_PROJECT="$project" ;;
  tree-listener) run_test "$out" code cmd/listener listener.test TestOnecopyListenerSend "${session[@]}" ;;
  head-dispatch | tree-dispatch) run_test "$out" code internal/dispatch/api dispatch.test TestOnecopyDispatchQueued "${session[@]}" ;;
  production-dispatch) run_test "$out" production internal/dispatch/api dispatch-production.test TestOnecopyDispatchQueued "${session[@]}" ;;
  esac
}

note "starting natsd"
"$work/bin/natsd" -p -1 -store_dir "$work/nats-store" >"$work/nats.log" 2>&1 &
nats_pid=$!
nats_url=
for _ in $(seq 120); do
  kill -0 "$nats_pid" 2>/dev/null || {
    cat -- "$work/nats.log" >&2
    fail "natsd ended before it was ready."
  }
  if grep -q 'Server is ready' "$work/nats.log"; then
    address=$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$work/nats.log" | head -n 1)
    [[ "$address" =~ ^[^:]+:[0-9]+$ ]] || fail "natsd is ready but named no client address."
    nats_url=nats://$address
    break
  fi
  sleep 0.25
done
[[ -n "$nats_url" ]] || fail "natsd was not ready within 30 seconds."
readonly nats_url

targets=()
for row in "${rows[@]}"; do
  read -r name _ <<<"$row"
  targets+=("ses_onecopy_$name")
done
run_test "$work/out/setup.json" code cmd/listener listener.test TestOnecopySetup ONECOPY_TARGETS="${targets[*]}"

: >"$work/out/rows.jsonl"
for row in "${rows[@]}"; do
  read -r name first second expect <<<"$row"
  attempt "$work/out/$name-first.json" "$first" "ses_onecopy_$name" "onecopy-$name"
  attempt "$work/out/$name-second.json" "$second" "ses_onecopy_$name" "onecopy-$name"
  for turn in first second; do
    writer=$first
    [[ "$turn" == first ]] || writer=$second
    jq -r --arg row "$name" --arg turn "$turn" --arg what "$(describe "$writer")" '
      "row \($row) \($turn), \($what): " +
      (if .writer == "listener" then "status \(.status), duplicate \(.duplicate)"
       else "queued \(.answer.queued), duplicate \(.answer.duplicate)" end) +
      ([.published[] | "; published on \(.subject) under \(.msg_id)"] | join("")) +
      "\n  answer: \(.answer | tojson)"' "$work/out/$name-$turn.json"
  done
  jq -c -n --arg row "$name" --arg expect "$expect" --slurpfile first "$work/out/$name-first.json" --slurpfile second "$work/out/$name-second.json" \
    '{row: $row, expect: $expect, first: $first[0], second: $second[0]}' >>"$work/out/rows.jsonl"
done
run_test "$work/out/read.json" code cmd/listener listener.test TestOnecopyRead
jq -s . "$work/out/rows.jsonl" >"$work/out/rows.json"

# A row expecting one copy holds when both attempts published, under one dedupe key, every publish
# under ForwardMsgID(dedupe key, LegacyAgentSubject(session)), the stream holds one copy on either
# form of the session's agent subject, the first answer is a stored send and the second the
# duplicate verdict. The control (two) holds when the stream holds two copies and the listener's
# publish went under the subject it was stored on, a converted one.
judged=$(jq -c --slurpfile store "$work/out/read.json" '
  def copies($t): [$store[0].messages[] | .subject | select(. == "notifications.agent.\($t)" or
    (startswith("notifications.agent.") and endswith(".\($t)") and (split(".") | length) == 4))] | length;
  def stored: if .writer == "listener" then .status == 200 and (.duplicate | not)
    else .answer.queued and (.answer.duplicate | not) and .answer.failure == "" and .answer.cutoff == null end;
  def duplicate_verdict: if .writer == "listener" then .status == 200 and .duplicate
    else .answer.queued and .answer.duplicate and .answer.failure == "" and .answer.cutoff == null end;
  .[] | .first.target as $t | ("notifications.agent." + $t) as $legacy
  | ([.first, .second] | map(.published) | add) as $published
  | ($published | map(.dedupe_key) | unique) as $keys
  | copies($t) as $copies
  | {row, expect, copies: $copies, ids: ($published | map(.msg_id) | unique), reasons: (
    if .expect == "one" then [
      (if (.first.published | length) == 0 then "the first attempt published nothing" else empty end),
      (if (.second.published | length) == 0 then "the second attempt published nothing" else empty end),
      (if ($keys | length) > 1 then "the attempts carried the dedupe keys \($keys | join(" and "))" else empty end),
      ($published[] | select(.msg_id != "\(.dedupe_key):\($legacy)") | "a publish on \(.subject) went under \(.msg_id), not \(.dedupe_key):\($legacy)"),
      (if $copies != 1 then "the stream holds \($copies) copies" else empty end),
      (if .first | stored | not then "the first answer is no stored send" else empty end),
      (if .second | duplicate_verdict | not then "the second answer is not the duplicate verdict" else empty end)
    ] else [
      (if $copies != 2 then "the stream holds \($copies) copies, not the two the control makes" else empty end),
      ([.first, .second][] | select(.writer == "listener") | .published[] | select(.subject == $legacy or .msg_id != "\(.dedupe_key):\(.subject)") |
        "the control listener published on \(.subject) under \(.msg_id), not under its converted subject")
    ] end)}' "$work/out/rows.json")

held=1
while IFS= read -r line; do
  if [[ "$(jq -r '.expect' <<<"$line")" == one ]]; then
    jq -r '"row \(.row): \(.copies) stored, ids \(.ids | join(", ")): " + (if .reasons == [] then "one copy" else "NOT ONE COPY: " + (.reasons | join("; ")) end)' <<<"$line"
  else
    jq -r '"row \(.row), the control: \(.copies) stored, ids \(.ids | join(", ")): " + (if .reasons == [] then "two copies, so the one-copy check fails, as it must" else "THE CONTROL DID NOT FAIL THE CHECK: " + (.reasons | join("; ")) end)' <<<"$line"
  fi
  [[ "$(jq -r '.reasons | length' <<<"$line")" == 0 ]] || held=
done <<<"$judged"

# Nothing the rows run may make the stream again: its identity after them is the one the setup read.
stream_before=$(jq -r '.stream_id' "$work/out/setup.json")
stream_after=$(jq -r '.stream_id' "$work/out/read.json")
if [[ -n "$stream_before" && "$stream_before" == "$stream_after" ]]; then
  printf 'stream %s: the same identity before and after the rows, %s messages, consumers %s\n' "$stream_after" \
    "$(jq '.messages | length' "$work/out/read.json")" "$(jq -c '[.consumers[] | {name, ack_floor, num_pending}]' "$work/out/read.json")"
else
  printf "THE STREAM'S IDENTITY MOVED: %s before the rows, %s after them\n" "$stream_before" "$stream_after"
  held=
fi

if [[ -n "$capture" ]]; then
  printf 'CAPTURE %s\n' "$(jq -c -n --arg tree "$code_sha" --arg production "$production_sha" \
    --slurpfile setup "$work/out/setup.json" --slurpfile rows "$work/out/rows.json" --slurpfile stream "$work/out/read.json" \
    '{tree: $tree, production_dispatch: $production, setup: $setup[0], rows: $rows[0], stream: $stream[0]}')"
fi
if [[ -n "$held" ]]; then
  control=
  [[ -z "$production" ]] || control=', and the control stored two'
  printf 'ONE COPY: every row that expects one stored one copy under the old-form id, the second answer the duplicate verdict%s\n' "$control"
  exit 0
fi
printf 'NOT ONE COPY: a row above did not hold\n'
exit 1
