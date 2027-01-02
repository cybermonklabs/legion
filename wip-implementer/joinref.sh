#!/bin/bash
# usage: joinref.sh <group ref or sha>: merges it with our head on the scratch branch and starts the runs of the join
cd "$(dirname "$0")"; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; H=$(cat heads.head)
git -C neworders fetch -q origin "+$1:refs/scratch/g0102-5b" || exit 1; G=$(git -C neworders rev-parse refs/scratch/g0102-5b); echo "group $G; holds our head: $(git -C neworders merge-base --is-ancestor $H $G && echo yes || echo no)"
git -C neworders merge-tree --write-tree --name-only $G $H > join.mt; echo "merge-tree exit $?"; sed -n 2,40p join.mt
cd red && git checkout -q --detach $G && git merge --no-ff -q -m "Scratch: the train's group with this branch, for a run only" $H 2>&1 | tail -5; git status --short | grep -E '^(UU|AA|DU|UD)' && exit 2
[ -z "${GO:-}" ] && { echo "merged $(git rev-parse HEAD); run again with GO=1 to push and start"; exit 0; }
git push -q -f origin HEAD:refs/heads/legion/INFRA-10403-onmain; C=$(git rev-parse HEAD); git ls-remote origin refs/heads/legion/INFRA-10403-onmain; cd ..
for g in j1 j2 j3 j4; do setsid nohup ./one.sh $C $g $(sed 's/^/--bazel /' miss.$g.txt | tr '\n' ' ') --request-limits > /dev/null 2>&1 & sleep 3; done; date -u +%T
