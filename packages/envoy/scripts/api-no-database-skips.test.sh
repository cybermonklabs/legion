#!/usr/bin/env bash
# Controls for the no-database API skip check, over rules_go test.xml reports.
set -euo pipefail

script="$(dirname "${BASH_SOURCE[0]}")/api-no-database-skips.sh"
work="${TEST_TMPDIR:?}/api-no-database-skips-control"
mkdir -p "$work"
log="$work/inner.log"
printf 'test output\n' > "$log"

report() {
  local path=$1
  shift
  {
    echo '<testsuites><testsuite name="api">'
    local item name state
    for item in "$@"; do
      name=${item%%=*}
      state=${item#*=}
      if [[ "$name" == "$item" ]]; then
        printf '<testcase name="%s"/>\n' "$name"
      else
        printf '<testcase name="%s"><%s/></testcase>\n' "$name" "$state"
      fi
    done
    echo '</testsuite></testsuites>'
  } > "$path"
}

run() {
  local expected=$1 file=$2 pattern=$3 actual=0
  GO_TEST_WRAP_TESTV=1 XML_OUTPUT_FILE="$file" bash "$script" "$log" -test.run "$pattern" > "$work/out" 2>&1 || actual=$?
  if [[ "$expected" == pass && "$actual" != 0 ]] || [[ "$expected" == fail && "$actual" == 0 ]]; then
    printf 'FAIL: expected %s, got %s: ' "$expected" "$actual"
    cat "$work/out"
    exit 1
  fi
}

# An unexpected nested skip must fail while a passing sibling remains evidence.
report "$work/unexpected.xml" TestOrdinary TestOrdinary/child=skipped
run fail "$work/unexpected.xml" '^(TestOrdinary)$'
report "$work/passing.xml" TestOrdinary TestOrdinary/child
run pass "$work/passing.xml" '^(TestOrdinary)$'

report "$work/unexpected-top.xml" TestOrdinary TestOther=skipped
run fail "$work/unexpected-top.xml" '^(TestOrdinary|TestOther)$'
# The real allowance (database-skips.sh's EXPECTED_SKIPS) is keyed by the full name; omitting its
# result is unknown.
report "$work/expected.xml" TestOrdinary TestCountedWorkOfOneWalkOfTheList=skipped
run pass "$work/expected.xml" '^(TestOrdinary|TestCountedWorkOfOneWalkOfTheList)$'
report "$work/missing-expected.xml" TestOrdinary
run fail "$work/missing-expected.xml" '^(TestOrdinary|TestCountedWorkOfOneWalkOfTheList)$'
run pass "$work/missing-expected.xml" '^(TestOrdinary)$'

report "$work/all-skipped.xml" TestCountedWorkOfOneWalkOfTheList=skipped
run fail "$work/all-skipped.xml" '^(TestCountedWorkOfOneWalkOfTheList)$'
report "$work/failed.xml" TestOrdinary=failure
run fail "$work/failed.xml" '^(TestOrdinary)$'
printf '<testsuites>' > "$work/broken.xml"
run fail "$work/broken.xml" '^(TestOrdinary)$'
run fail "$work/absent.xml" '^(TestOrdinary)$'
report "$work/repeated.xml" TestOrdinary TestOrdinary=skipped
run fail "$work/repeated.xml" '^(TestOrdinary)$'
run fail "$work/passing.xml" '^(.*)$'

echo 'api-no-database-skips.test.sh: passed'
