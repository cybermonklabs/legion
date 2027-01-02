# Runs inside the Job: the launch test and the two that main repaired, at the change and at main.
set -u
N='^(TestTaskLaunchRejectsStaleOrAbsentAssignedPull|TestAFrameHidesTheActAndOriginOfABrokerTokensWriter)$'; A='^TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart1$'
M=3545d38306987278e37ff4f816118f456acea963
run() { # name
	(cd packages/envoy && go test -c -tags testhooks -o /tmp/$1-legion.test ./internal/dispatch/api/tests/legion && go test -c -tags testhooks -o /tmp/$1-access.test ./internal/dispatch/api/tests/access) || { echo "BUILD FAILED $1"; return; }
	for p in legion access; do
		[[ $p == legion ]] && n=$N c=6 || n=$A c=1
		echo "=== $1 $p at $(git rev-parse --short=12 HEAD) $(date +%T)"
		(cd packages/envoy/internal/dispatch/api/tests/$p && /tmp/$1-$p.test -test.count=$c -test.v -test.timeout 12m -test.run "$n") 2>&1 | grep -E '^ *--- |_test\.go:[0-9]+: |^(ok|PASS|FAIL|panic)' | grep -v 'cloned from' | cut -c1-500 | head -60
	done
}
run change
git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && run main
