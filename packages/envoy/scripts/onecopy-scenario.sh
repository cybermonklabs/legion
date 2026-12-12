#!/usr/bin/env bash
# Separate release builds must exercise their own routes and builders, not copies of them.
# Run captures and mixed-release scenarios in a builds Job; --compare builds nothing.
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

# Separate runs mint different envelope IDs, timestamps and stream IDs. Compare raw bytes as
# well as decoded JSON so normalization does not hide a changed encoding.
readonly normalize='
def varying: "event_id", "source_event_id", "trace_id", "issued_at", "last_seen", "envelope_id", "updated_at", "stream_id";
def shape: if type == "string" and . != "" then "<varies:string>" elif type == "number" then "<varies:number>" else . end;
def norm: walk(if type == "object" then with_entries(if (.key | IN(varying)) then .value |= shape else . end) else . end);
def bytes: reduce varying as $k (.;
  gsub("\"\($k)\":\"[^\"]+\""; "\"\($k)\":\"<varies:string>\"")
  | gsub("\"\($k)\":[0-9]+"; "\"\($k)\":<varies:number>"));
def wire: .bytes = (.data | bytes) | .data |= (fromjson | norm);
def attempt: norm | .published |= map(wire);
{
  registered: .setup.registered,
  rows: [.rows[] | {row, expect, first: (.first | attempt), second: (.second | attempt)}],
  stream: {
    stream_id: (.stream.stream_id | shape),
    messages: [.stream.messages[] | wire],
    consumers: .stream.consumers
  },
  retained: (.retained
    | .stream_id |= shape
    | .exchanges |= map(norm | .bytes |= bytes)
    | .send |= attempt
    | .delivery |= (.stream_id |= shape | .message |= wire))
}'

if ((${#compare[@]} > 0)); then
  for file in "${compare[@]}"; do
    [[ -f "$file" && -r "$file" ]] || fail "$file is not a file this script can read."
    jq -e '
      (.setup.stream_id | type) == "string" and (.rows | type) == "array"
      and (.stream.messages | type) == "array" and (.stream.consumers | type) == "array"
      and (.retained.exchanges | type) == "array" and (.retained.delivery.consumer_after | type) == "object"
    ' "$file" >/dev/null 2>&1 ||
      fail "$file is no capture of this script: give the JSON of a CAPTURE line."
    jq -e '.setup.stream_id != "" and .setup.stream_id == .stream.stream_id' "$file" >/dev/null ||
      fail "the stream's identity moved within the run $file records: $(jq -r '"\(.setup.stream_id) before the rows, \(.stream.stream_id) after them"' "$file")."
    jq -e '
      .setup.stream_id as $id
      | .retained.stream_id == $id and .retained.delivery.stream_id == $id
        and all(.retained.exchanges[] | select(.name == "named-granted"); .answer.delivery.stream_id == $id)
    ' "$file" >/dev/null || fail "a retained exchange names another stream in $file."
  done
  before=$(jq "$normalize" "${compare[0]}") || fail "${compare[0]} could not be read as a capture."
  after=$(jq "$normalize" "${compare[1]}") || fail "${compare[1]} could not be read as a capture."
  if [[ "$before" == "$after" ]]; then
    printf 'EQUAL: every answer, refusal, scoped grant, wire and stored byte string, subject, header and consumer position matches after explicit ID/time normalization; each run kept its own stream identity\n'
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

# A builds Job's shallow clone may not contain the other release.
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

build() {
  local binary=$1 name=$2 package=$3
  shift 3
  note "building $binary from $package of $name"
  (cd -- "$work/$name/packages/envoy" && GOWORK=off GOTOOLCHAIN=auto go test -c -o "$work/bin/$binary" "$@" "./$package") ||
    fail "the test binary of $package did not build in $name."
}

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
  # A converted-subject ID must break the same one-copy assertion the unchanged queued path passes.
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
printf 'null\n' >"$work/out/retained.json"
if [[ -n "$capture" ]]; then
  run_test "$work/out/scopes.json" code cmd/listener listener.test TestOnecopyScoped
  attempt "$work/out/retained-send.json" tree-listener ses_onecopy_scoped onecopy-scoped
  run_test "$work/out/delivery.json" code cmd/listener listener.test TestOnecopyConsume ONECOPY_TARGET=ses_onecopy_scoped
  jq -e '
    .status == 200 and (.duplicate | not) and (.published | length) == 1
    and .published[0].subject == "notifications.agent.ses_onecopy_scoped"
    and .published[0].msg_id == "agent.ses_onecopy_scoped.onecopy-scoped:notifications.agent.ses_onecopy_scoped"
  ' "$work/out/retained-send.json" >/dev/null || fail "the retained send did not store one legacy publication."
  jq -c --slurpfile send "$work/out/retained-send.json" --slurpfile delivery "$work/out/delivery.json" \
    '. + {send: $send[0], delivery: $delivery[0]}' "$work/out/scopes.json" >"$work/out/retained.json"
  jq -r '.exchanges[] | "retained \(.name): status \(.status), grant \(.grant | tojson)\n  response bytes: \(.bytes | tojson)"' "$work/out/retained.json"
  jq -c '{send, delivery}' "$work/out/retained.json"
fi
run_test "$work/out/read.json" code cmd/listener listener.test TestOnecopyRead
jq -s . "$work/out/rows.jsonl" >"$work/out/rows.json"
if [[ -n "$capture" ]]; then
  jq -e --slurpfile retained "$work/out/retained.json" '
    $retained[0] as $r
    | any(.messages[];
        .sequence == $r.delivery.message.sequence and .subject == $r.delivery.message.subject
        and .headers == $r.delivery.message.headers and .data == $r.delivery.message.data)
      and any(.consumers[]; . == $r.delivery.consumer_after)
      and $r.send.published[0].data == $r.delivery.message.data
      and $r.send.published[0].headers == $r.delivery.message.headers
  ' "$work/out/read.json" >/dev/null || fail "the retained delivery differs from the wire, stored message or final consumer position."
fi

# Both destination forms must deduplicate against the legacy subject, including across releases.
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
    --slurpfile retained "$work/out/retained.json" \
    '{tree: $tree, production_dispatch: $production, setup: $setup[0], rows: $rows[0], stream: $stream[0], retained: $retained[0]}')"
fi
if [[ -n "$held" ]]; then
  control=
  [[ -z "$production" ]] || control=', and the control stored two'
  printf 'ONE COPY: every row that expects one stored one copy under the old-form id, the second answer the duplicate verdict%s\n' "$control"
  exit 0
fi
printf 'NOT ONE COPY: a row above did not hold\n'
exit 1
