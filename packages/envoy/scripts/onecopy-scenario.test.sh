#!/usr/bin/env bash
# Mutations of captured exchanges must remain visible to the comparator; no server or build is
# needed to test that boundary.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
readonly script="${project_root}/packages/envoy/scripts/onecopy-scenario.sh"
if (($# != 0 && $# != 2)); then
  printf 'usage: %s [<before capture> <after capture>]\n' "$0" >&2
  exit 2
fi
readonly before_capture="${1:-${project_root}/packages/envoy/scripts/testdata/onecopy/capture-base.json}"
readonly head_capture="${2:-${project_root}/packages/envoy/scripts/testdata/onecopy/capture-head.json}"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
trap 'rm -rf "$temporary_dir"' EXIT
readonly fake_bin_dir="${temporary_dir}/bin"
readonly calls="${temporary_dir}/calls"
readonly scratch="${temporary_dir}/scratch"
readonly out="${temporary_dir}/out"
readonly err="${temporary_dir}/err"
mkdir -p "$fake_bin_dir" "$scratch"
: >"$calls"

# A refused invocation must stop before any build or scratch-tree creation.
cat >"${fake_bin_dir}/go" <<'EOF'
#!/usr/bin/env bash
printf 'go %s\n' "$*" >>"$ONECOPY_TEST_CALLS"
exit 1
EOF
cat >"${fake_bin_dir}/git" <<'EOF'
#!/usr/bin/env bash
printf 'git %s\n' "$*" >>"$ONECOPY_TEST_CALLS"
if [[ " $* " == *' rev-parse '* && " $* " == *' HEAD^{commit} '* ]]; then
  printf '%s\n' 1111111111111111111111111111111111111111
  exit 0
fi
exit 1
EOF
chmod +x "${fake_bin_dir}/go" "${fake_bin_dir}/git"

fail() {
  printf 'FAIL: %s\n' "$1"
  printf -- '--- stdout ---\n%s\n--- stderr ---\n%s\n' "$(<"$out")" "$(<"$err")"
  exit 1
}

status=0
run_scenario() {
  status=0
  PATH="${fake_bin_dir}:${PATH}" TMPDIR="$scratch" ONECOPY_TEST_CALLS="$calls" bash "$script" "$@" >"$out" 2>"$err" || status=$?
}

expect_usage() {
  local name=$1
  shift
  run_scenario "$@"
  if [[ "$status" -ne 2 ]] || ! grep -q '^usage: .* --production-dispatch <commit> \[--capture\]$' "$err" ||
    ! grep -q -- '--capture --tree <commit>$' "$err" || ! grep -q -- '--compare <before capture> <after capture>$' "$err"; then
    fail "$name: exit ${status}, want 2 with the usage"
  fi
  printf 'PASS: %s is refused with the usage and exit 2\n' "$name"
}

readonly sha=2222222222222222222222222222222222222222
expect_usage 'no argument'
expect_usage '--capture alone' --capture
expect_usage 'a --tree without --capture' --tree "$sha"
expect_usage 'a --production-dispatch with no value' --production-dispatch
expect_usage 'an empty --production-dispatch' --production-dispatch ''
expect_usage 'an empty --tree' --capture --tree ''
expect_usage 'a --production-dispatch given twice' --production-dispatch "$sha" --production-dispatch "$sha"
expect_usage 'a --tree given twice' --capture --tree "$sha" --tree "$sha"
expect_usage 'a --capture given twice' --capture --capture --tree "$sha"
expect_usage 'a --production-dispatch with a --tree' --production-dispatch "$sha" --tree "$sha"
expect_usage 'a --compare of one file' --compare "$before_capture"
expect_usage 'a --compare with a --capture' --compare "$before_capture" "$head_capture" --capture
expect_usage 'a --compare with a --production-dispatch' --production-dispatch "$sha" --compare "$before_capture" "$head_capture"
expect_usage 'a --compare given twice' --compare "$before_capture" "$head_capture" --compare "$before_capture" "$head_capture"
expect_usage 'an unknown argument' --production-dispatch "$sha" --out "$temporary_dir"

run_scenario --capture --tree no-such-commit
if [[ "$status" -ne 1 ]] || ! grep -qF 'no-such-commit is not a commit of' "$err" || ! grep -qF 'Give its full sha' "$err" ||
  grep -q ' fetch ' "$calls"; then
  fail "a name the checkout does not hold: exit ${status}, want 1 asking for a full sha, with no fetch"
fi
printf 'PASS: a name the checkout does not hold is refused with exit 1 and fetches nothing\n'

: >"$calls"
run_scenario --production-dispatch "$sha"
if [[ "$status" -ne 1 ]] || ! grep -qF "${sha} could not be fetched from origin" "$err" ||
  [[ "$(grep -c ' fetch ' "$calls")" != 1 ]] || ! grep -qF " fetch --quiet --no-tags --depth=1 origin ${sha}" "$calls"; then
  fail "a full sha origin does not give: exit ${status}, want 1 after one fetch of it"
fi
printf 'PASS: a full sha the checkout lacks is fetched from origin once, and refused with exit 1 when that fails\n'

if grep -q '^go ' "$calls" || [[ -n "$(ls -A "$scratch")" ]]; then
  fail "a refused case ran go or made a directory under TMPDIR: $(<"$calls")"
fi
printf 'PASS: no refused case ran go or made a directory under TMPDIR\n'

expect_compare() {
  local name=$1 want=$2 verdict=$3
  run_scenario --compare "$4" "$5"
  if [[ "$status" -ne "$want" ]] || [[ "$(tail -n 1 "$out")" != "$verdict"* ]]; then
    fail "$name: exit ${status}, want ${want} with ${verdict}"
  fi
  printf 'PASS: %s compares %s\n' "$name" "$verdict"
}

mutate() {
  jq -c "$2" "$head_capture" >"${temporary_dir}/$1.json"
  printf '%s\n' "${temporary_dir}/$1.json"
}

for file in "$before_capture" "$head_capture"; do
  if ! jq -e '
    (.retained.exchanges | map(.name)) == ["named-granted", "person-refused", "named-refused", "empty-refused", "inactive-token"]
    and .retained.delivery.consumer_after.ack_floor.consumer_seq == 1
    and .retained.delivery.consumer_after.ack_floor.stream_seq > 0
  ' "$file" >/dev/null; then
    fail "$file needs regeneration with onecopy-scenario.sh --capture --tree <commit>; it has no complete scoped/refusal/acknowledgement capture"
  fi
done
expect_compare "the base's capture beside the head's" 0 EQUAL "$before_capture" "$head_capture"
varied=$(mutate varied '
  def vary: walk(if type == "object" then with_entries(
    if (.key | IN("event_id", "source_event_id", "trace_id", "envelope_id")) and .value != "" then .value = "v"
    elif (.key | IN("issued_at", "last_seen", "updated_at")) then .value = 1
    elif .key == "stream_id" then .value = "0000000000000000000000000000000a"
    else . end) else . end);
  def wire: fromjson | vary | tojson;
  def attempt: vary | .published |= map(.data |= wire);
  vary
  | .rows |= map(.first |= attempt | .second |= attempt)
  | .stream.messages |= map(.data |= wire)
  | .retained.exchanges |= map(.bytes |= (if endswith("\n") then (rtrimstr("\n") | wire) + "\n" else wire end))
  | .retained.send |= attempt
  | .retained.delivery.message.data |= wire')
readonly varied
# shellcheck disable=SC2016 # $head is jq's variable
if jq -e --slurpfile head "$head_capture" '. == $head[0]' "$varied" >/dev/null; then
  fail "the varied capture is the head's own"
fi
expect_compare 'a capture whose every value a run varies is another' 0 EQUAL "$head_capture" "$varied"

expect_compare 'a renamed field of a stored message' 1 DIFFERENT "$head_capture" \
  "$(mutate renamed '.stream.messages[0].data |= (fromjson | with_entries(if .key == "payload_summary" then .key = "summary" else . end) | tojson)')"
if ! grep -q '^-.*"payload_summary"' "$out" || ! grep -q '^+.*"summary"' "$out"; then
  fail "the comparison of a renamed field does not show the field in its diff"
fi
printf 'PASS: the diff names the renamed field\n'

spaced=$(mutate spaced '.stream.messages[0].data |= (split(",\"source\":") | join(", \"source\":"))')
readonly spaced
# shellcheck disable=SC2016 # $head is jq's variable
if ! jq -e --slurpfile head "$head_capture" \
  '(.stream.messages[0].data | fromjson) == ($head[0].stream.messages[0].data | fromjson) and .stream.messages[0].data != $head[0].stream.messages[0].data' \
  "$spaced" >/dev/null; then
  fail "the spaced capture's data is not the head's JSON in other bytes"
fi
expect_compare 'the same JSON of a stored message in other bytes' 1 DIFFERENT "$head_capture" "$spaced"
expect_compare 'a changed header of a stored message' 1 DIFFERENT "$head_capture" \
  "$(mutate header '.stream.messages[0].headers["Nats-Msg-Id"] |= map(split(":notifications.agent.") | join(":notifications.agent.INFRA."))')"
expect_compare "a changed consumer's position" 1 DIFFERENT "$head_capture" \
  "$(mutate position '.stream.consumers[0].ack_floor.stream_seq += 1')"
expect_compare 'an emptied event id, a shape a run never gives' 1 DIFFERENT "$head_capture" \
  "$(mutate emptied '.stream.messages[0].data |= (fromjson | .event_id = "" | tojson)')"
expect_compare 'a second stored copy' 1 DIFFERENT "$head_capture" \
  "$(mutate second '.stream.messages += [.stream.messages[0] | .sequence = 99]')"
expect_compare 'a changed coded refusal' 1 DIFFERENT "$head_capture" \
  "$(mutate refusal-code '.retained.exchanges[4].answer.code = "ANOTHER_REFUSAL"')"
expect_compare 'a scoped refusal answered as granted' 1 DIFFERENT "$head_capture" \
  "$(mutate refusal-status '.retained.exchanges[1].status = 200')"
expect_compare 'a widened caller project grant' 1 DIFFERENT "$head_capture" \
  "$(mutate grant '.retained.exchanges[0].grant.projects += ["INFRA"]')"
expect_compare 'a changed refused subject' 1 DIFFERENT "$head_capture" \
  "$(mutate refused-subject '.retained.exchanges[2].answer.refused = ["notifications.dispatch.issue.SECOND.>"]')"
expect_compare 'changed refusal response bytes' 1 DIFFERENT "$head_capture" \
  "$(mutate refusal-bytes '.retained.exchanges[4].bytes |= sub("\"code\":"; "\"code\": ")')"
expect_compare 'a widened granted consumer filter' 1 DIFFERENT "$head_capture" \
  "$(mutate granted-filter '.retained.delivery.consumer_before.filter_subjects += ["notifications.dispatch.issue.INFRA.>"]')"
expect_compare 'an acknowledgement that did not advance' 1 DIFFERENT "$head_capture" \
  "$(mutate unacked '.retained.delivery.consumer_after.ack_floor = .retained.delivery.consumer_before.ack_floor')"
expect_compare 'changed delivered message bytes' 1 DIFFERENT "$head_capture" \
  "$(mutate delivery-bytes '.retained.delivery.message.data |= sub(",\"source\":"; ", \"source\":")')"

run_scenario --compare "$head_capture" "$(mutate moved '.stream.stream_id = "0000000000000000000000000000000b"')"
if [[ "$status" -ne 1 ]] || ! grep -qF "the stream's identity moved within the run" "$err"; then
  fail "a capture whose stream changed its identity: exit ${status}, want 1 naming the move"
fi
printf 'PASS: a capture whose stream changed its identity within its run is refused with exit 1\n'

run_scenario --compare "$head_capture" "$(mutate registration-stream '.retained.exchanges[0].answer.delivery.stream_id = "0000000000000000000000000000000b"')"
if [[ "$status" -ne 1 ]] || ! grep -qF 'a retained exchange names another stream' "$err"; then
  fail "a registration naming another stream: exit ${status}, want 1 naming the mismatch"
fi
printf 'PASS: a registration naming another stream is refused with exit 1\n'

printf '{"rows": []}\n' >"${temporary_dir}/no-capture.json"
run_scenario --compare "$head_capture" "${temporary_dir}/no-capture.json"
if [[ "$status" -ne 1 ]] || ! grep -qF 'is no capture of this script' "$err"; then
  fail "a file that is no capture: exit ${status}, want 1"
fi
printf 'PASS: a file that is no capture is refused with exit 1\n'
