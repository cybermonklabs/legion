#!/usr/bin/env bash
# packages/envoy/scripts/onecopy-scenario.test.sh
#
# Proves onecopy-scenario.sh's argument rules and its comparison of two captures, with no build and
# no server: a stand-in go and a stand-in git on PATH record each call. It asserts, one PASS line
# each: that every form the usage does not name is refused with the usage and exit 2; that a commit
# the checkout does not hold is refused with exit 1, a full sha after one fetch of it from origin;
# that no refused case ran go or made a directory under TMPDIR; and, on the captures of the base
# and the head under testdata/onecopy (its README names the runs that printed them), that the two
# compare EQUAL, that a capture compares EQUAL with itself after every value a run varies is
# changed, and that a renamed field, the same JSON in other bytes, a changed header, a changed
# consumer position, an emptied id and a second copy each compare DIFFERENT, and that a capture
# whose stream changed its identity within its run, and a file that is no capture, are refused with
# exit 1.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
readonly script="${project_root}/packages/envoy/scripts/onecopy-scenario.sh"
readonly captures="${project_root}/packages/envoy/scripts/testdata/onecopy"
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

# --- A stand-in go, which records its arguments and fails, and a stand-in git, which records its
# arguments, answers HEAD's sha and fails every other call, so a case that reaches a fetch or a
# build shows in the record and stops there. ---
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

# run_scenario ARG... runs the script with ARG..., the stand-ins first on PATH and TMPDIR the
# scratch directory, and sets status to its exit status.
status=0
run_scenario() {
  status=0
  PATH="${fake_bin_dir}:${PATH}" TMPDIR="$scratch" ONECOPY_TEST_CALLS="$calls" bash "$script" "$@" >"$out" 2>"$err" || status=$?
}

# expect_usage NAME ARG... runs the script with ARG... and requires exit 2 with the usage.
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
expect_usage 'a --compare of one file' --compare "${captures}/capture-base.json"
expect_usage 'a --compare with a --capture' --compare "${captures}/capture-base.json" "${captures}/capture-head.json" --capture
expect_usage 'a --compare with a --production-dispatch' --production-dispatch "$sha" --compare "${captures}/capture-base.json" "${captures}/capture-head.json"
expect_usage 'a --compare given twice' --compare "${captures}/capture-base.json" "${captures}/capture-head.json" --compare "${captures}/capture-base.json" "${captures}/capture-head.json"
expect_usage 'an unknown argument' --production-dispatch "$sha" --out "$temporary_dir"

# --- Commits the checkout does not hold. ---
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

# --- The comparison, on the captures of the base and the head. ---
# expect_compare NAME STATUS VERDICT BEFORE AFTER requires the comparison of BEFORE with AFTER to
# exit STATUS with VERDICT on its last line.
expect_compare() {
  local name=$1 want=$2 verdict=$3
  run_scenario --compare "$4" "$5"
  if [[ "$status" -ne "$want" ]] || [[ "$(tail -n 1 "$out")" != "$verdict"* ]]; then
    fail "$name: exit ${status}, want ${want} with ${verdict}"
  fi
  printf 'PASS: %s compares %s\n' "$name" "$verdict"
}

# mutate NAME FILTER writes the head's capture with the jq FILTER applied to it, and prints its path.
mutate() {
  jq -c "$2" "${captures}/capture-head.json" >"${temporary_dir}/$1.json"
  printf '%s\n' "${temporary_dir}/$1.json"
}

expect_compare "the base's capture beside the head's" 0 EQUAL "${captures}/capture-base.json" "${captures}/capture-head.json"

# Every value a run varies, another of the same shape: each id that is not empty, each time, and
# the stream's identity, the same before and after the rows.
varied=$(mutate varied '
  def vary: walk(if type == "object" then with_entries(
    if (.key | IN("event_id", "source_event_id", "trace_id", "envelope_id")) and .value != "" then .value = "v"
    elif (.key | IN("issued_at", "last_seen")) then .value = 1 else . end) else . end);
  vary | .stream.messages |= map(.data |= (fromjson | vary | tojson))
  | .setup.stream_id = "0000000000000000000000000000000a" | .stream.stream_id = .setup.stream_id')
readonly varied
# shellcheck disable=SC2016 # $head is jq's variable
if jq -e --slurpfile head "${captures}/capture-head.json" '. == $head[0]' "$varied" >/dev/null; then
  fail "the varied capture is the head's own"
fi
expect_compare 'a capture whose every value a run varies is another' 0 EQUAL "${captures}/capture-head.json" "$varied"

expect_compare 'a renamed field of a stored message' 1 DIFFERENT "${captures}/capture-head.json" \
  "$(mutate renamed '.stream.messages[0].data |= (fromjson | with_entries(if .key == "payload_summary" then .key = "summary" else . end) | tojson)')"
if ! grep -q '^-.*"payload_summary"' "$out" || ! grep -q '^+.*"summary"' "$out"; then
  fail "the comparison of a renamed field does not show the field in its diff"
fi
printf 'PASS: the diff names the renamed field\n'

spaced=$(mutate spaced '.stream.messages[0].data |= (split(",\"source\":") | join(", \"source\":"))')
readonly spaced
# shellcheck disable=SC2016 # $head is jq's variable
if ! jq -e --slurpfile head "${captures}/capture-head.json" \
  '(.stream.messages[0].data | fromjson) == ($head[0].stream.messages[0].data | fromjson) and .stream.messages[0].data != $head[0].stream.messages[0].data' \
  "$spaced" >/dev/null; then
  fail "the spaced capture's data is not the head's JSON in other bytes"
fi
expect_compare 'the same JSON of a stored message in other bytes' 1 DIFFERENT "${captures}/capture-head.json" "$spaced"
expect_compare 'a changed header of a stored message' 1 DIFFERENT "${captures}/capture-head.json" \
  "$(mutate header '.stream.messages[0].headers["Nats-Msg-Id"] |= map(split(":notifications.agent.") | join(":notifications.agent.INFRA."))')"
expect_compare "a changed consumer's position" 1 DIFFERENT "${captures}/capture-head.json" \
  "$(mutate position '.stream.consumers[0].ack_floor.stream_seq += 1')"
expect_compare 'an emptied event id, a shape a run never gives' 1 DIFFERENT "${captures}/capture-head.json" \
  "$(mutate emptied '.stream.messages[0].data |= (fromjson | .event_id = "" | tojson)')"
expect_compare 'a second stored copy' 1 DIFFERENT "${captures}/capture-head.json" \
  "$(mutate second '.stream.messages += [.stream.messages[0] | .sequence = 3]')"

run_scenario --compare "${captures}/capture-head.json" "$(mutate moved '.stream.stream_id = "0000000000000000000000000000000b"')"
if [[ "$status" -ne 1 ]] || ! grep -qF "the stream's identity moved within the run" "$err"; then
  fail "a capture whose stream changed its identity: exit ${status}, want 1 naming the move"
fi
printf 'PASS: a capture whose stream changed its identity within its run is refused with exit 1\n'

printf '{"rows": []}\n' >"${temporary_dir}/no-capture.json"
run_scenario --compare "${captures}/capture-head.json" "${temporary_dir}/no-capture.json"
if [[ "$status" -ne 1 ]] || ! grep -qF 'is no capture of this script' "$err"; then
  fail "a file that is no capture: exit ${status}, want 1"
fi
printf 'PASS: a file that is no capture is refused with exit 1\n'
