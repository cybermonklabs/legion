#!/usr/bin/env bash
set -euo pipefail

say() { printf 'database-skips-check: %s\n' "$*" >&2; }

log=${1:?usage: database-skips-check.sh <test log> <test arguments>...}
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so the log holds no test's events and no skip can be counted; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so no skip is counted; run with --config=ci to count them"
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
  dispatch/internal/?*) package=internal/dispatch/${package#dispatch/internal/} ;;
  *)
    say "$label is not a target under packages/envoy"
    exit 2
    ;;
esac

selected=${GO_TEST_SELECTED_TESTS:-}
[[ -f $selected && -v GO_TEST_EFFECTIVE_SKIP ]] || { say 'the wrapper supplied no effective selection'; exit 2; }
import="github.com/sjawhar/envoy/$package"
test2json="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/bazel/go/test2json"
[[ -x $test2json ]] || {
  say "no test2json at $test2json: the check's target holds //bazel/go:test2json in its data"
  exit 2
}
pinned_jq="$TEST_SRCDIR/_main/packages/envoy/scripts/pinned-jq"
[[ -x $pinned_jq/jq ]] || {
  say "no jq at $pinned_jq/jq: the check's target holds //packages/envoy/scripts:pinned_jq in its data"
  exit 2
}
export PATH="$pinned_jq:$PATH"
events=$(mktemp)
trap 'rm -f "$events"' EXIT
"$test2json" -p "$import" <"$log" >"$events"
if [[ ${GO_TEST_DISJOINT_SELECTION:-} == true ]]; then
  record=${GO_TEST_CHECK_CASE_RECORD:-}
  if [[ -s $selected || ! -f $record || $(<"$record") != '{"complete":true}' ]]; then
    say 'the disjoint selection requires a completed empty case record'
    exit 1
  fi
  if ! jq -es --arg pkg "$import" '
    any(.[]; .Package == $pkg and .Action == "pass" and .Test == null)
    and all(.[]; .Test == null and .Action != "fail")
  ' "$events" >/dev/null; then
    say 'the disjoint selection requires a passing package with no case events'
    exit 1
  fi
  say 'the target selection contains no tests on this target'
  echo 'database_skips=0'
  exit 0
fi
echo "database-skips-check: //packages/envoy/$package:${label##*:}"
"$TEST_SRCDIR/_main/packages/envoy/scripts/database-skips.sh" --report "$events" --selected "$selected" --package "$import"
