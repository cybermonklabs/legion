#!/usr/bin/env bash
set -euo pipefail

say() { printf 'backend-count-check: %s\n' "$*" >&2; }

log=${1:?usage: backend-count-check.sh <test log> <test arguments>...}
shift
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so the log holds no test's events and no store-form row can be counted; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so no store-form row is counted; run with --config=ci to count them"
  exit 0
fi
[[ -f $log ]] || {
  say "no test log at $log"
  exit 2
}
label=${TEST_TARGET:?Bazel sets TEST_TARGET to the label it tests}
label=${label#@@}
label=${label#@}
package=${label#//}
package=${package%%:*}
case $package in
  packages/envoy/?*) package=${package#packages/envoy/} ;;
  *)
    say "$label is not a target under packages/envoy"
    exit 2
    ;;
esac

run=''
while [[ $# -gt 0 ]]; do
  case $1 in
    -test.run | --test.run) [[ $# -lt 2 ]] || { run=$2 && shift; } ;;
    -test.run=* | --test.run=*) run=${1#*=} ;;
  esac
  shift
done
if ! [[ $run =~ ^\^\(([A-Za-z0-9_|]+)\)\$$ ]]; then
  say "$label runs with -test.run '${run}', not a list of its store-form tests, ^(Name|Name|...)\$"
  exit 2
fi
IFS='|' read -r -a tests <<<"${BASH_REMATCH[1]}"

envoy="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/packages/envoy"
test2json="$TEST_SRCDIR/_main/bazel/go/test2json"
[[ -x $test2json ]] || {
  say "no test2json at $test2json: the check's target holds //bazel/go:test2json in its data"
  exit 2
}
pinned_jq="$envoy/scripts/pinned-jq"
[[ -x $pinned_jq/jq ]] || {
  say "no jq at $pinned_jq/jq: the check's target holds //packages/envoy/scripts:pinned_jq in its data"
  exit 2
}
export PATH="$pinned_jq:$PATH"
events=$(mktemp)
trap 'rm -f "$events"' EXIT
"$test2json" -p "github.com/cybermonklabs/legion/packages/envoy/$package" <"$log" >"$events"
echo "backend-count-check: //packages/envoy/$package:${label##*:}"
"$envoy/scripts/backend-count.sh" --report "$events" -- "${tests[@]}"
