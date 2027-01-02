set -u
echo "$FILTER" | base64 -d > /tmp/filter.py
A='TestTaskFailedReviewWhileProducerIsClosedSurvivesRelease|TestTaskConfirmedLaunchCanReceiveNoticeAfterInputReopens|TestTaskReleasedDuringFailureRoundRetakeIncludesExactFindings|TestRetiredAttestedReviewKeepsOnlyItsHistoricalReceipt|TestTaskPlanCancellationSettlesItsLastOwedRoundMember|TestReaddedTaskWaitsForRoundThatStillOwesItsCancelledAttempt|TestTaskTakenWithoutLaunchCanRetakeAfterInputsChange|TestTaskRetakeTransfersActiveCIFixAndItsFindings|TestRunReportRejectsNewDecisionBlocksAndReplaysStoredSummary'
B='TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites54|TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites22'
D='TestARowsPolicyKeepsEachGate|TestArtifactIDRoutesValidateBeforeDatabaseUse|TestTheIssueKeyCensusPartsHoldEveryRow|TestASettleThatStopsBetweenPartsEndsAsOneThatDidNot'
run() { # name commit regex count
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	echo "=== $1 at $(git rev-parse HEAD) $(date +%T)"
	(cd packages/envoy && go test -json -count=$4 -tags testhooks -timeout 40m -run "^($3)\$" ./internal/dispatch/api) > "/tmp/$1.json" 2>&1
	echo "=== $1 exit $? $(date +%T)"; python3 /tmp/filter.py "/tmp/$1.json"
	python3 - "/tmp/$1.json" "$1" <<'PY'
import json,sys,collections
c=collections.defaultdict(collections.Counter)
for l in open(sys.argv[1],errors='replace'):
    try: e=json.loads(l)
    except ValueError: continue
    t=e.get('Test','')
    if t and '/' not in t and e.get('Action') in('pass','fail','skip'): c[t][e['Action']]+=1
for t in sorted(c): print('RESULT',sys.argv[2],t,dict(c[t]))
PY
}
for r in $RUNS; do n=${r%%=*}; s=${r#*=}
	case $n in
		deliv) run deliv "$s" 'TestASettlementWaitingOnTheOwnersLockAcrossTheCutoffRollsBack' 3;;
		parts) run parts "$s" "$PARTS" 2;;
		reached) run reached "$s" "$REACHED" 1;;
		*) run "$n" "$s" "$A|$B|$D" 1;;
	esac
done
