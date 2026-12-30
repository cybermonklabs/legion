#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd); root=$(git -C "$here" rev-parse --show-toplevel); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
label=TestASessionWithANewLinkSignsInWithItsTokenUnderANewLabel
listed=TestAConnectionFromBeforeANewLinkIsListedUnderItsSessionUntilFromPathEnds
run() { go test -count=1 -timeout 12m -v -run "$2" ./cmd/cipherd >"/tmp/$1.log" 2>&1; echo "CONTROL $1: go test exit $?"
  grep -E '^ *--- (PASS|FAIL)|_test.go:[0-9]+:|^(FAIL|ok|panic)|cannot use|undefined' "/tmp/$1.log" | cut -c1-700; }
run none "^($label|$listed)\$"
while read -r name test; do
  echo "=== CONTROL $name -> $test"
  patch -d "$root" -p1 --no-backup-if-mismatch <"$here/$name.patch" || { echo "CONTROL $name: DOES NOT APPLY"; continue; }
  run "$name" "^$test\$"
  patch -d "$root" -p1 -R --no-backup-if-mismatch <"$here/$name.patch" >/dev/null || { echo "CONTROL $name: NOT TAKEN BACK"; exit 1; }
done <<L
new-link-ends-the-sessions-connections $listed
list-asked-for-after-the-login $listed
looked-for-by-the-present-paths-label $listed
label-without-the-link $label
new-link-answered-and-not-stored $label
new-link-moves-the-session $label
L
