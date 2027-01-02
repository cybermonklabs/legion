#!/bin/bash
# wip.sh: pushes nw's HEAD and the scripts of this directory to the branch that keeps unfinished work. It needs no checkout.
cd "$(dirname "$0")"; export GIT_INDEX_FILE=$PWD/wip.index; rm -f $GIT_INDEX_FILE
F="gt.sh tc.sh rt.sh rtplain.sh rtcount.sh stag.sh later2.sh cmpstart.sh counts.py checks.sh mutate.py redp2.sh desc8.py pr-later.v7.md pr-later.v8.md res-neg.md res-fixed-link.md res-same-link.md wip.sh $*"
if grep -lE 'gs://|\.internal\b|\.svc\b|password' $(echo $F | sed 's/wip.sh//'); then echo "a private name in the files above: nothing pushed"; exit 1; fi
H=$(git -C nw rev-parse HEAD); git -C nw read-tree $H
for f in $F; do b=$(git -C nw hash-object -w "$PWD/$f"); git -C nw update-index --add --cacheinfo 100644,$b,wip-implementer/$f; done
for f in scratch-compare/run.sh scratch-compare/judge.sh packages/envoy/internal/dispatch/api/tests/closeprobe/order_probe_test.go packages/envoy/internal/dispatch/api/tests/closeprobe/close_probe_test.go; do
  [ -f cmp/$f ] && git -C nw update-index --add --cacheinfo 100644,$(git -C nw hash-object -w "$PWD/cmp/$f"),$f; done
C=$(git -C nw commit-tree $(git -C nw write-tree) -p $H -m 'wip: the unfinished work and the scripts of the implementer; never to merge (INFRA-10403)' -m 'Omp-Session: 01a2d0e3-087c-73f5-b1e0-4a01cf1bb545
Legion-Role: implementer'); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
git -C nw push -f origin $C:refs/heads/legion/INFRA-10403-implementer-wip 2>&1 | tail -1; echo "$C"
