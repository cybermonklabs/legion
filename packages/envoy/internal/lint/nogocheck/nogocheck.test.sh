#!/usr/bin/env bash
set -euo pipefail
usage='usage: nogocheck.test.sh <nogo findings of the fixture> <under a build tag> <of the importer> <under the tag>'
dir=${1:?$usage} tagged=${2:?$usage} importer=${3:?$usage} importer_tagged=${4:?$usage}
testdata=packages/envoy/internal/lint/nogocheck/testdata
fixture=$testdata/internal/dispatch/nogotest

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
reported() { grep -q -E "(^|/)${3:-$fixture}/$1: ${2:-livecommits: }" <<<"$log" && echo true || echo false; }
unreported() { [ "$(reported "$@")" = false ] && echo true || echo false; }
read_log() {
  [ -d "$1" ] || { echo "nogocheck: $1 is no directory of nogo findings" >&2; exit 1; }
  log=$(cat "$1/nogo.log" 2>/dev/null || true)
  echo "$2:"
  printf '%s\n' "${log:-(none: nogo found nothing)}"
  echo
}

read_log "$dir" "The fixture's nogo log"

echo "case: a file the build leaves out"
check "the write in commit_darwin.go is reported" "$(reported 'commit_darwin.go:4:[0-9]+')"
echo "case: //nolint"
check "the write behind //nolint:livecommits is reported" "$(reported 'helper.go:6:[0-9]+')"
check "the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"
echo "case: a file behind a build tag"
self='self-assignment of n'
check "without its tag, the finding in tagged.go is not reported" "$(unreported 'tagged.go:6:[0-9]+' "$self")"
echo
read_log "$tagged" "The fixture's nogo log under its build tag"
check "under its tag, the finding in tagged.go is reported" "$(reported 'tagged.go:6:[0-9]+' "$self")"
check "under its tag, the write behind //nolint is reported" "$(reported 'helper.go:7:[0-9]+')"
echo "case: a package that names no tag, and imports one whose facts change with a tag"
wrong=' format %d has arg "a string" of wrong type string'
echo
read_log "$importer" "The importer's nogo log"
check "without the import's tag, the call of Printf is reported" "$(reported 'importer.go:10:[0-9]+' "fmt.Printf$wrong" "$testdata/importer")"
check "without the import's tag, the call of Logf is not reported" "$(unreported 'importer.go:11:[0-9]+' ".*Logf$wrong" "$testdata/importer")"
echo
read_log "$importer_tagged" "The importer's nogo log under the import's tag"
check "under the import's tag, the call of Logf is reported" "$(reported 'importer.go:11:[0-9]+' ".*Logf$wrong" "$testdata/importer")"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
