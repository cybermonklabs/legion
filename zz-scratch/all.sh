#!/usr/bin/env bash
# Run from the root of a checkout that holds the cases: the cases with no break, then each break in
# turn, applied from the patch beside this script and taken back. Each break ends in one line, RED,
# SURVIVED or ERROR; a patch that does not apply or a package that does not build is an ERROR.
set -u
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$PWD
work=$(mktemp -d)
verdicts=()

run_case() { # <name> <package under packages/envoy> <timeout> <test regexp>: sets verdict
  local name=$1 path=$2 timeout=$3 tests=$4 log=$work/$1.log
  if ! (cd "$root/packages/envoy" && go test -c -o "$work/case.test" "./$path") >"$log" 2>&1; then
    verdict="ERROR the package does not build"
    sed -n 1,40p "$log"
    return
  fi
  (cd "$root/packages/envoy/$path" && "$work/case.test" -test.v -test.count=1 -test.timeout="$timeout" -test.run "$tests") >"$log" 2>&1
  local status=$?
  grep -E '^\s*--- (FAIL|PASS|SKIP)' "$log" | grep -v 'TestTheWorkerKeepsQ/[a-z_]*/' | cut -c1-200
  local test=${tests#^} asserted
  test=${test%%\$*}
  asserted=$(grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | grep -vE 'storetest: |cloned from' | cut -c1-500 | sed -n 1,12p)
  if [ $status -eq 0 ] && grep -q '^--- PASS' "$log"; then
    verdict="SURVIVED exit 0"
  elif [ $status -ne 0 ] && grep -qE "^--- FAIL: ($test) " "$log" && [ -n "$asserted" ]; then
    verdict="RED exit $status"
    printf '%s\n' "$asserted"
  else
    verdict="ERROR exit $status with no failure of the named test"
    tail -20 "$log"
  fi
}

green() {
  echo "== green $1"
  run_case "green-${1//\//-}" "$1" 10m "$2"
  verdicts+=("green $1: ${verdict/SURVIVED/PASSED}")
}

broken() { # <patch name> <package> <timeout> <test regexp>
  echo "== $1"
  if ! git -C "$root" apply --check "$here/$1.patch" || ! git -C "$root" apply "$here/$1.patch"; then
    verdicts+=("$1: ERROR the patch does not apply")
    return
  fi
  run_case "$1" "$2" "$3" "$4"
  verdicts+=("$1: $verdict")
  git -C "$root" apply -R "$here/$1.patch" || { echo "cannot take $1 back"; exit 1; }
}

refs=internal/dispatch/refs api=internal/dispatch/api
wakes='^TestEachReleaseOfAClaimWakesTheMarkLoop$'
reads='^TestEveryStoredReadAnswersQOfItsReader$'
green cmd/dispatch '^(TestTheServerCountsAWriteOnItsMarksWake|TestEachReleaseOfAClaimWakesTheMarkLoop|TestMarkBacklinkCountsMarksEveryIssue)$'
green $api '^(TestEveryStoredReadAnswersQOfItsReader|TestTheRouteDeclaresEachCountForm|TestNoSaveCallsAWritingFunctionOfTheCount|TestAFailedRightsCheckKeepsTheNoticeOwed|TestACountStoredBetweenTheFirstFramesReadAndItsPlaceIsNoticed|TestBacklinkCountView|TestBacklinkCountRecovery|TestASubscriptionIsRegisteredBeforeItsFirstFrameReads|TestAnUnsubscribeFreesTheSlotOfARefusedBacklinkCountView|TestTheVisualShotReadsWriteOnlyTheirCaches)$'
green $refs '^TestMarkEveryIssueMarksEveryIssue$'

broken b5-mark-every-issue-notice $refs 100s '^TestMarkEveryIssueMarksEveryIssue$'
broken b11-command-marks-nothing cmd/dispatch 100s '^TestMarkBacklinkCountsMarksEveryIssue$'
broken b16-server-marks-wake cmd/dispatch 4m '^TestTheServerCountsAWriteOnItsMarksWake$'
broken b14-server-counts-wake cmd/dispatch 100s "$wakes"
broken b15-server-claims-wake cmd/dispatch 100s "$wakes"
broken c2-first-frame-other-sql $api 5m "$reads"
broken c3-service-read-as-nobody $api 5m "$reads"

echo "== verdicts"
printf '%s\n' "${verdicts[@]}"
rm -rf "$work"
