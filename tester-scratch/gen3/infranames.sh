#!/usr/bin/env bash
# infranames.sh: which of the five infra tests passed by name in the labels run of the join: logs/infra-names-j1.txt
J=$(cd "$(dirname "$0")" && pwd); W=$(mktemp -d); u=$(grep -hoE 'gs://[^ ,]*artifacts\.tar\.gz' $J/logs/labels-j1.log $J/logs/labels-j1.launch | sort -u | tail -1); echo "$u"
gcloud storage cp -q "$u" $W/a.tgz >/dev/null 2>&1; tar xzf $W/a.tgz -C $W; : > $J/logs/infra-names-j1.txt
for t in TestTheContainmentRenderKeepsDispatchsInboxSubscribe TestTheContainmentRenderAnswersDispatchsOutboxOnItsInbox TestNoPushConsumerReachesDispatchsOutboxInbox TestDispatchHoldsBackARefusedReleaseOnlyThroughTheTargetGroup TestDispatchConstructTakesEveryInputFromAnotherResource; do
 if grep -rqaE -- "--- FAIL: $t|--- SKIP: $t" $W; then echo "BAD $t"; elif grep -rqaE -- "--- PASS: $t " $W; then case $t in TestDispatch*) echo "infra/aws PASS $t";; *) echo "infra/core PASS $t";; esac; else echo "NOT NAMED $t"; fi; done | tee $J/logs/infra-names-j1.txt; rm -rf $W
