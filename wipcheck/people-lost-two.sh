#!/usr/bin/env bash
# people-lost-two.sh: the change's own tests, and then the tests of two conditions with each condition undone; a condition whose tests stay green is not held by them
bash wipcheck/people-lost-new.sh; own=$?
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
undo() {
  file=packages/envoy/internal/dispatch/api/$1; cp "$file" "$TMPDIR/undo.$$"
  [ "$(grep -cF -- "$2" "$file")" = 1 ] || { echo "=== undo $1: its place is not there once"; return; }
  OLD=$2 NEW=$3 perl -0pi -e 's/\Q$ENV{OLD}\E/$ENV{NEW}/' "$file"
  (cd packages/envoy && go test -tags testhooks -count=1 -timeout 20m -run "$5" "./internal/dispatch/api/tests/$4" 2>&1) | grep -aE '^(ok|FAIL|#|--- )|_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' | grep -v storetest | cut -c1-400 | head -8; echo "=== undone in $1 rc=${PIPESTATUS[0]}"
  cp "$TMPDIR/undo.$$" "$file"; rm -f "$TMPDIR/undo.$$"
}
undo sight.go 'carried && listed != ""' 'carried' access 'TestAReaderIsHeldToAListedProjectAndNotToALostOne'
undo capability_judges_records.go 'caller.Project.Key() == "" ||' '!caller.Project.Tied() ||' checks 'TestCapabilityKeepsAnOwedHiddenCheckUnreadable'
exit $own
