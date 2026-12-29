#!/usr/bin/env bash
# twobuild-remote.sh <head> <base>: the roll of the base's real build and the head's in a Job, then control 27.
# The test compiles the head's server apart, so the control's overlay goes in GOFLAGS.
set -uo pipefail
H=$1 BASE=$2 F=${RT_ROOT:?} P=/work/tester-proof OUT=/work/tmp/base; mkdir -p $P $OUT /work/tmp/mut
[ "$(git -C $F rev-parse HEAD)" = "$H" ] || exit 65; cd $F
s=$SECONDS; bash packages/envoy/scripts/build-dispatch-build.sh --commit $BASE --out $OUT >$P/base-build.log 2>&1; echo "base build exit=$? secs=$((SECONDS-s)) $(cat $OUT/COMMIT 2>/dev/null)"; tail -3 $P/base-build.log | cut -c1-300
cat "$RT_INPUTS/zz_raise.go.txt" >> packages/envoy/cmd/dispatch/twobuild_outbox_roll_test.go; cp packages/envoy/cmd/dispatch/twobuild_outbox_roll_test.go $P/
cd packages/envoy; T="TestZZAStartRaisesTheEventIDsWhileTheOtherBuildSends|TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold|TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce|TestForwardRepairTransitionThroughBrokerCallout"
export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=$OUT; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT; bad=0
run() { s=$SECONDS; GOFLAGS="$3" go test -tags twobuild -parallel 1 -count=1 -json -timeout 30m -run "^($T)\$" ./cmd/dispatch/ >$P/$1.json 2>$P/$1.stderr; c=$?
  echo "$1 exit=$c want=$2 secs=$((SECONDS-s)) $(python3 -c "
import json,sys
print(' '.join(e['Action']+':'+e['Test'] for e in map(json.loads,open('$P/$1.json')) if e.get('Test') and e['Action'] in('pass','fail','skip')))") $(bash scripts/database-skips.sh --report $P/$1.json "-run=^($T)\$" --package github.com/sjawhar/envoy/cmd/dispatch 2>&1 | tail -1)"
  grep -oE '(the other build.s start moved|sends: events)[^"]*' $P/$1.json | cut -c1-250 | head -8
  grep -oE 'twobuild_outbox_roll_test\.go:[0-9]+: [^"]*(want|gave up|killed)[^"]*' $P/$1.json | cut -c1-300 | head -6; head -c 600 $P/$1.stderr; [ $c = $2 ] || bad=1; }
run roll 0 ""; [ "$(git -C $F status --porcelain)" = " M packages/envoy/cmd/dispatch/twobuild_outbox_roll_test.go" ] || bad=1; echo "TWOBUILD DONE bad=$bad"; exit $bad
