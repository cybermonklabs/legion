#!/bin/bash
# quick.sh <file>=<name>...: puts single files into wip-events/ of INFRA-10462/wip-events without an index
cd /legion/scratch/tmp/i10462/clone1; P=$(cat ../f/events/WIPTEXT)
L=$(git ls-tree $P:wip-events)
for a in "$@"; do b=$(git hash-object -w "${a%%=*}"); n=${a##*=}; L=$(printf '%s\n' "$L" | awk -F'\t' -v n="$n" '$2!=n'; printf '100644 blob %s\t%s\n' $b "$n"); done
S=$(printf '%s\n' "$L" | git mktree)
R=$( (git ls-tree $P | awk -F'\t' '$2!="wip-events"'; printf '040000 tree %s\twip-events\n' $S) | git mktree)
X=$(git commit-tree $R -p $P -m "scratch: the state of the events")
git push -q https://github.com/cybermonklabs/legion $X:refs/heads/INFRA-10462/wip-events; r=$?; [ $r = 0 ] && echo $X > ../f/events/WIPTEXT; echo "push $r $X"
