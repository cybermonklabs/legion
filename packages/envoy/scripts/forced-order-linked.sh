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

width=${GOMAXPROCS:-}
if [[ ! $width =~ ^0*[1-9][0-9]*$ ]]; then
  width=$(nproc)
fi
export -f run_package
export module bins events_dir test2json

# Package logs are replayed separately so partial output from one cannot hide another's verdict.
jobs=() logs=()
for package in "$@"; do
  log=$work/${#logs[@]}.log
  jobs+=("$package" "$log")
  logs+=("$log")
done
status=0
printf '%s\0' "${jobs[@]}" |
  xargs -0 -n 2 -P "$width" bash -euo pipefail -c 'run_package "$1" >"$2" 2>&1' _ || status=1
for log in "${logs[@]}"; do
  cat "$log"
done
exit "$status"
