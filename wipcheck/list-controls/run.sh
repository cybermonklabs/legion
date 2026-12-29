#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd); root=$(git -C "$here" rev-parse --show-toplevel); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
part=$1; parts=$2; only=${3:-.}
all='^(TestASessionHasOneListOfProjectsAtATime|TestARenewedCredentialKeepsItsSessionsList|TestASessionsListOutlivesItsLoginsAndItsMoves|TestAProgramWithAnotherListComesInByItselfOnceTheFirstOneIsFree|TestAProgramWhoseListWasChangedKeepsItsRunningConnection|TestAListEndsWithItsLoginWhateverTheAuthServicesClockSays|TestTheListOfProjectsCountsUnderAWordOfItsOwn|TestATypeScriptHostWithAnotherListComesInByItselfOnceTheFirstOneIsFree)$'
run() { go test -count=1 -timeout 4m -v -run "$all" ./cmd/cipherd >"/tmp/control.log" 2>&1; echo "CONTROL $1: go test exit $?"
  grep -E '^ *--- FAIL|_live_test.go:[0-9]+: [^>]|gave up|^(FAIL|ok|panic)|cannot use|undefined|declared and not used' /tmp/control.log | grep -v '_test.go:[0-9]*: < ' | cut -c1-420 | sort | uniq -c | sort -rn | head -40; }
(cd "$root" && bun install --frozen-lockfile >/tmp/install.log 2>&1) || { tail -5 /tmp/install.log; exit 1; }
[ "$part" = 0 ] && run none
n=0; missed=0
while read -r patch test; do
  n=$((n + 1)); [ $((n % parts)) = "$part" ] && [[ $patch =~ $only ]] || continue
  source="$here/$patch"; [ -f "$source" ] || source="$root/$patch"
  echo "=== CONTROL $patch -> $test"
  patch -d "$root" -p1 --no-backup-if-mismatch <"$source" >/dev/null || { echo "CONTROL $patch: DOES NOT APPLY"; missed=1; continue; }
  run "$patch"
  grep -qE -- "--- FAIL: $test( |\$)" /tmp/control.log && echo "CAUGHT $patch by $test" || { echo "MISSED $patch: $test did not fail"; missed=1; }
  patch -d "$root" -p1 -R --no-backup-if-mismatch <"$source" >/dev/null || { echo "CONTROL $patch: NOT TAKEN BACK"; exit 1; }
done <"$here/controls.txt"
echo "CONTROLS DONE part $part of $parts, missed=$missed"
exit "$missed"
