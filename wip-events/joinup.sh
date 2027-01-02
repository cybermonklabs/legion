#!/bin/bash
# joinup.sh: join.py on JOINED as four commits on STAND, gofmt and conflict marks checked. Writes WIPJ; pushes nothing.
cd /legion/scratch/tmp/i10462/clone1; J=$(cat ../f/events/JOINED); S=$(cat ../f/events/STAND)
R=$(python3 -I ../tools/ce.py . $J ../f/events/join.py joined) || { echo "the solver failed"; exit 1; }
[ -n "$R" ] || { echo "no commit"; exit 1; }; echo "joined $R"
M=$(git diff --name-only -G'^(<<<<<<<|=======|>>>>>>>)( |$)' $S $R); [ -z "$M" ] || { echo "marks left in:"; echo "$M"; git diff -G'^(<<<<<<<|=======|>>>>>>>)( |$)' $S $R | grep -n '^+\(<<<<<<<\|=======\|>>>>>>>\)' && exit 1; }
for f in $(git diff --name-only --diff-filter=d $S $R -- '*.go'); do git show $R:$f > ../f/events/fmt/x.go; d=$(gofmt -d ../f/events/fmt/x.go 2>&1); [ -z "$d" ] || { echo "fmt $f"; echo "$d" | sed -n 1,30p; }; done
H=WIPJ ../f/events/split.sh $R $S || exit 1
date -u +%H:%MZ
