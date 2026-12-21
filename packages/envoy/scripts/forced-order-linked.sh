#!/usr/bin/env bash
set -euo pipefail

test2json=$(realpath "${1:?expected test2json}")
bins=$(realpath "${2:?expected the directory of race binaries}")
[[ ${3:-} == -C && $# -ge 5 ]] || { echo 'usage: forced-order-linked.sh <test2json> <binaries> -C <module directory> <package>...' >&2; exit 2; }
module=$4
shift 4

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/forced-order.XXXXXX")
trap 'rm -rf "$work"' EXIT
if [[ -n ${TEST_UNDECLARED_OUTPUTS_DIR:-} ]]; then
  events_dir=$TEST_UNDECLARED_OUTPUTS_DIR
elif [[ -n ${RUNNER_TEMP:-} ]]; then
  events_dir=$RUNNER_TEMP/go-test-events
else
  events_dir=$work
fi
mkdir -p "$events_dir"

run_package() {
  local dir name package binary events status=0
  dir=${1#./}
  dir=${dir%/}
  name=${dir##*/}
  package=github.com/sjawhar/envoy/$dir
  binary=$bins/$name.test
  if [[ ! -x $binary ]]; then
    printf 'FAIL\t%s\t(missing test binary: %s)\n' "$package" "$binary"
    return 1
  fi
  events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-$name-XXXXXX")
  cd "$module/$dir"
  "$test2json" -t -p "$package" "$binary" -test.v=test2json -test.run '^TestForcedOrder' \
    -test.count=1 -test.paniconexit0 -test.timeout "${GO_TEST_TIMEOUT:-10m}" >"$events" || status=$?
  jq -rj '.Output // empty' "$events"
  if ((status != 0)); then
    printf 'FAIL\t%s\n' "$package"
    return "$status"
  fi
  # A binary can exit successfully without running a case (no matching tests, all skipped, or TestMain).
  if ! jq -es --arg pkg "$package" '
    any(.[]; .Package == $pkg and .Action == "pass" and ((.Test // "") | test("^TestForcedOrder[^/]*$")))
    and (last | .Package == $pkg and .Action == "pass" and .Test == null)
  ' "$events" >/dev/null; then
    printf 'FAIL\t%s\t(no TestForcedOrder test ran in: %s)\n' "$package" "$package"
    return 1
  fi
  jq -r --arg pkg "$package" 'select(.Action == "pass" and .Test == null) | "ok\t\($pkg)\t\(.Elapsed)s"' "$events"
}

# Package logs are replayed separately so partial output from one cannot hide another's verdict.
pids=() logs=()
for package in "$@"; do
  log=$work/${#pids[@]}.log
  run_package "$package" >"$log" 2>&1 &
  pids+=("$!")
  logs+=("$log")
done
status=0
for i in "${!pids[@]}"; do
  wait "${pids[i]}" || status=1
  cat "${logs[i]}"
done
exit "$status"
