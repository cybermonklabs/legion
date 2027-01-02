#!/bin/bash
# runall.sh <sha> <branch> <tag> <labels prefix> <job number>... : the label jobs of a head, four at a time
cd /legion/scratch/tmp/i10462; sha=$1 branch=$2 tag=$3 pre=$4; shift 4
printf '%s\n' "$@" | xargs -P 4 -I{} sh -c "bash tools/runhead.sh $sha $branch f/hdeploys/$pre{}.labels f/hdeploys/$tag-{}.log > f/hdeploys/$tag-{}.sum 2>&1"
for n in "$@"; do echo "== $n of $(wc -l < f/hdeploys/$pre$n.labels)"; tr '\r' '\n' < f/hdeploys/$tag-$n.log | grep -aE '^Executed|^ERROR|^//.*(FAILED|TIMEOUT|NO STATUS)' | sort -u | cut -c1-200; done
