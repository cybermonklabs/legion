#!/bin/bash
# land.sh <edits.py>: the edits on WIP as four commits on MOUNT, gofmt checked, pushed to INFRA-10462/events. Stops at the first fault.
cd /legion/scratch/tmp/i10462/clone1; W=$(cat ../f/events/WIP); M=$(cat ../f/events/MOUNT)
R=$(python3 -I ../tools/ce.py . $W $1 tmp) || { echo "the edits failed"; exit 1; }
[ -n "$R" ] || { echo "no commit"; exit 1; }; echo "repaired $R"
for f in $(git diff --name-only --diff-filter=d $W $R -- '*.go'); do git show $R:$f > ../f/events/fmt/x.go; d=$(gofmt -d ../f/events/fmt/x.go 2>&1); [ -z "$d" ] || { echo "$f"; echo "$d"; exit 1; }; done
git diff --stat $W $R | cat
../f/events/split.sh $R $M || exit 1
N=$(cat ../f/events/WIP)
git push -q --force-with-lease=refs/heads/INFRA-10462/events:$W https://github.com/cybermonklabs/legion $N:refs/heads/INFRA-10462/events; echo "push $? $N"; date -u +%H:%MZ
