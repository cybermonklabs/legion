# Runs inside the Job. C the head, NT, NL and BT the control commits.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py
grep -m1 'model name' /proc/cpuinfo; rc=0
run() { # name commit packages regex [go test arguments...]
	local name=$1 commit=$2 pkgs=$3 re=$4; shift 4
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$commit" && git checkout -qf "$commit" || { rc=1; return; }
	echo "=== $name at $(git rev-parse HEAD)"
	(cd packages/envoy && go test -json -count=1 -tags testhooks -timeout 60m "$@" -run "$re" $pkgs) > "/tmp/$name.json" 2>&1
	code=$?; echo "=== $name exit $code"; python3 /tmp/filter.py "/tmp/$name.json"
}
D=./internal/dispatch/docs S=./internal/dispatch/store
try='^TestAWriteInTheTryWindowGoesBeforeTheStep$'
limit='^(TestAStepThatEndsAtItsLimitStoresNothingAndIsNamed|TestThreeEndsInARowForOneDocumentRaiseTheSecondCount|TestAReadUnderTheLockThatEndsAtTheLimitIsCounted|TestTheRepairOfStaleExcerptsEndsAtItsLimitAndIsTriedAgain|TestTheCloseOfADeletedRoomEndsAtItsLimitAndIsTriedAgain|TestAPassTooSlowAtEachSizeHalvesUntilItEnds|TestAStepThatKeepsItsLocksTooLongEndsAndSavesNothing)$'
own='^(TestAPassTooSlowAtEachSizeHalvesUntilItEnds|TestAStepThatEndsAtItsLimitStoresNothingAndIsNamed|TestThreeEndsInARowForOneDocumentRaiseTheSecondCount|TestOnlyACompleteIndexClearsTheEnds|TestTheEventCursorWaitsForACommentWhoseOwnerIsHeld|TestTheObjectPassStaysOwedWhileAnOwnerIsHeld|TestTheCloseOfADeletedRoomEndsAtItsLimitAndIsTriedAgain|TestThreeEndsInARowAreCountedForADocumentPutOffBeforeTheServerStarted|TestAWriteInTheTryWindowGoesBeforeTheStep|TestAReadUnderTheLockThatEndsAtTheLimitIsCounted|TestTheBlockIndexTickHoldsNeitherTheEventLogNorAnXIDWhileWaitingForAnOwner|TestTheRepairOfStaleExcerptsEndsAtItsLimitAndIsTriedAgain|TestARepairThatGetsHalfOfItsOwnersRepairsThose|TestAStepThatIsNotDoneWithItsSubjectKeepsItsEndsInARow|TestTheEndsOfASubjectStayInARowUntilADayWithoutATry|TestAStepThatKeepsItsLocksTooLongEndsAndSavesNothing)$'
run own "$C" "$D $S" "$own" -race; [[ $code == 0 ]] || rc=1
run control-try "$NT" "$D" "$try"; [[ $code != 0 ]] || rc=1
run control-limit "$NL" "$D $S" "$limit"; [[ $code != 0 ]] || rc=1
run base-try "$BT" "$D" "$try"; [[ $code != 0 ]] || rc=1
export LOCK_HOLDS_COPIES=1 LOCK_HOLDS_REPEAT=1
run timed-one-copy "$C" "$D" '^TestMeasureLockHolds$' -v; [[ $code == 0 ]] || rc=1
python3 - <<'PY'
import json
for line in open('/tmp/timed-one-copy.json', errors='replace'):
    try: e = json.loads(line)
    except ValueError: continue
    if e.get('Action') == 'output' and 'TestMeasureLockHolds' in e.get('Test', '') and 'INFO' not in e['Output'] and 'storetest:' not in e['Output']: print('T', e['Output'].rstrip()[:700])
PY
exit $rc
