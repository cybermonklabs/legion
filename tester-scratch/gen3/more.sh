G=$(cd "$(dirname "$0")" && pwd); H=eaad6933cf6e0f559ad1ea8d6157136c74d6f2e4
(bash $G/gopos.sh $H extra -h1) & sleep 45
(cd /legion/workspaces/cybermonklabs/legion/infra-9586; "$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --title "INFRA-9586 containment and AWS health" --out $G/logs/infra-h1.log --tail 60 --bazel //packages/envoy/infra/core:layoutlive_test --bazel //packages/envoy/infra/aws:aws_test --test-arg -test.v > $G/logs/infra-h1.launch 2>&1; echo "infra-h1 exit $?") & wait; date -u +%T
grep -hE '^tester: ' $G/logs/pos-extra-h1.log | cut -c1-300
tr -d '\026' < $G/logs/infra-h1.log | grep -hE -- '--- (PASS|FAIL|SKIP): (TestNoPush|TestTheContainment|TestDispatchConstructTakes|TestDispatchHoldsBack)|PASSED|FAILED|NO STATUS' | cut -c1-170 | sort -u | head -20; tail -2 $G/logs/infra-h1.launch | cut -c1-200
