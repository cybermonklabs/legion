#!/usr/bin/env bash
# repair.sh <full sha> <ref>: at the head that repairs the three timed tests: show the difference, check out, stage the case groups, the changed tests ten times and controls 1 to 5 and 7, launch both Jobs, then run my stalls in the pod.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 R=$2; S=${H:0:8}; C=$N/clone2; P=fe67e31a538acfb212082227387bedb1b8dfe476
U=$(git --no-optional-locks -C "$LEGION_WORKSPACE" remote get-url origin); git -C $C fetch -q "$U" "+$R:refs/tester/repair"; [ "$(git -C $C rev-parse refs/tester/repair)" = "$H" ] || { echo "$R is not $H"; exit 2; }
git -C $C merge-base --is-ancestor $P $H && echo "contains fe67e31a"; git -C $C log --oneline $P..$H | cat; git -C $C diff --stat $P $H | cat
[ -z "$(git -C $C diff --name-only $P $H | grep -v '_test\.go$')" ] || echo "NOT TESTS ALONE: $(git -C $C diff --name-only $P $H | grep -v '_test\.go$' | tr '\n' ' ')"
git -C $C diff $P $H > $N/diffs/repair-$S.diff
[ -z "$(git -C $C status --short)" ] && git -C $C checkout -q --detach $H
O=internal/dispatch/outbox; bash $N/jobs/stage-merged.sh $H 956c17e6dbd847cacaae3bb50b6a9a1aae581d3a c01,c02,c03,c04,c05,c07 $O:TestALaneWindowKeepsItsOrderThroughAFailedSend,$O:TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches,$O:TestABatchCutOffInFlightKeepsItsOrder
rm -rf $N/mut-stall/st1 $N/mut-stall/st2; python3 $N/mk45.py $C/packages/envoy $N/mut-stall | tail -1
bash $N/launch-seq45.sh $H pos ctl-rest & J=$!
bash $N/detached.sh $N/repro/stall.sh $N/repro/stall-$S.out; cat $N/repro/stall-$S.out
wait $J; for p in pos ctl-rest; do echo "== $p"; grep -E '^(OK|BAD)|^ |ORDER JOB|stored as gs' $N/logs/order-$S-$p.log | cut -c1-330; done; echo REPAIR DONE
