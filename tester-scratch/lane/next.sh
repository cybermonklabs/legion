#!/usr/bin/env bash
# next.sh <full new head> <full earlier head> <directory of the earlier list>: everything a new head needs, up to the start: fetch, c-stream's staging, the labels whose package has the same BUILD file, six parts, the GitHub groups; prints what differs.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1 A=$2 O=$3; S=${H:0:8}; cd $W/trial
for _ in 1 2 3 4 5 6 7 8; do timeout 40 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null && break; sleep 2; done; git cat-file -e $H^{commit} || { echo "no commit $H"; exit 1; }
git log --format='%h %p | %s' $A..$H | cut -c1-140 | head; git diff --stat $A $H | cut -c1-120 | tail -20; echo "bus tree: $(git rev-parse $A:packages/envoy/internal/bus | cut -c1-8) $(git rev-parse $H:packages/envoy/internal/bus | cut -c1-8)"
timeout 120 python3 $L/same.py $H $A $O $L/own-$S | cut -c1-400; [ -s $L/own-$S/rest.txt ] && echo "labels to look at: $(wc -l < $L/own-$S/rest.txt)"
