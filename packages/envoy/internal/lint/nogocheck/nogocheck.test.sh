#!/usr/bin/env bash
set -euo pipefail
dir=${1:?usage: nogocheck.test.sh <nogo findings directory> <//line fixture>=<its nogo findings directory>...}
shift
package=packages/envoy/internal/lint/nogocheck
fixture=$package/testdata/internal/dispatch/nogotest

PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
reported() { grep -q -E "(^|/)$fixture/$1: livecommits: " <<<"$log" && echo true || echo false; }

[ -d "$dir" ] || { echo "nogocheck: $dir is no directory of nogo findings" >&2; exit 1; }
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
echo "The fixture's nogo log:"
printf '%s\n' "${log:-(none: nogo found nothing)}"
declare -A line_logs
for pair in "$@"; do
  line_fixture=${pair%%=*}
  line_logs[$line_fixture]=$(cat "${pair#*=}/nogo.log") || { echo "nogocheck: no nogo log of $line_fixture to read" >&2; exit 1; }
  echo "$line_fixture's nogo log:"
  printf '%s\n' "${line_logs[$line_fixture]}"
  grep -q -E "(^|/)$package/$line_fixture/z_anchor.go:4:[0-9]+: self-assignment" <<<"${line_logs[$line_fixture]}" ||
    { echo "nogocheck: nogo's log of $line_fixture lacks its anchor's self-assignment, so what else it lacks says nothing" >&2; exit 1; }
done
echo

echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported 'commit_darwin.go:4:[0-9]+')"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported 'helper.go:6:[0-9]+')"
check "the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"
echo "case: a //line directive that names a file the rule's config leaves out"
named() { grep -q -E "(^|/)$package/$1/$2:[0-9]+: registrationcauses: $3" <<<"${line_logs[$1]}" && echo true || echo false; }
check "a cause in a file with no directive is reported" "$(named testdata/cmd/listener plain.go:3 'refusedPlain ')"
check "the cause under the directive is reported at its own file and line" "$(named testdata/cmd/listener hidden.go:8 'refusedHidden ')"
check "a list the rule cannot read is reported at its own file and line" "$(named testdata/unreadable/cmd/listener hidden.go:6 'registrationRefusalCauses is no composite literal')"
check "a list with no value is reported at the file on disk" "$(named testdata/valueless/cmd/listener hidden.go:2 'no non-test file of the listener declares registrationRefusalCauses with a value')"
check "a missing cause type is reported at the file on disk" "$(named testdata/untyped/cmd/listener hidden.go:2 'the listener declares no type registrationRefusal')"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
