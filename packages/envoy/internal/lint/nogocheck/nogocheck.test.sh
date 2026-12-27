#!/usr/bin/env bash
set -euo pipefail
dir=${1:?usage: nogocheck.test.sh <nogo findings directory> <nogo findings directory of each //line fixture>...}
shift
fixture=packages/envoy/internal/lint/nogocheck/testdata/internal/dispatch/nogotest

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
line_log=$(for findings in "$@"; do cat "$findings/nogo.log" 2>/dev/null || true; done)
echo "The fixture's nogo log:"
printf '%s\n' "${log:-(none: nogo found nothing)}"
echo "The //line fixtures' nogo logs:"
printf '%s\n' "${line_log:-(none: nogo found nothing)}"
echo

echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported 'commit_darwin.go:4:[0-9]+')"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported 'helper.go:6:[0-9]+')"
check "the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"
echo "case: a //line directive that names a file the rule's config leaves out"
testdata=packages/envoy/internal/lint/nogocheck/testdata
named() { grep -q -E "(^|/)$testdata/$1:[0-9]+: registrationcauses: $2" <<<"$line_log" && echo true || echo false; }
check "a cause in a file with no directive is reported" "$(named 'cmd/listener/plain.go:3' 'refusedPlain ')"
check "the cause under the directive is reported at its own file and line" "$(named 'cmd/listener/hidden.go:8' 'refusedHidden ')"
check "a list the rule cannot read is reported at its own file and line" "$(named 'unreadable/cmd/listener/hidden.go:6' 'registrationRefusalCauses is no composite literal')"
check "a list with no value is reported at the file on disk" "$(named 'valueless/cmd/listener/hidden.go:2' 'no non-test file of the listener declares registrationRefusalCauses with a value')"
check "a missing cause type is reported at the file on disk" "$(named 'untyped/cmd/listener/hidden.go:2' 'the listener declares no type registrationRefusal')"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
