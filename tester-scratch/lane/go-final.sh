#!/usr/bin/env bash
# go-final.sh <full new head>: #15475's final head: fetch, the list of cba315ef checked against it, the parts, c-stream's staging, and the file ready. Stops where a package of the list has a BUILD file that differs by more than source names.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1 A=cba315ef83bd0f0dad105543ca15ffafe6a6b01a O=/legion/scratch/tmp/own-cba3; S=${H:0:8}; D=$L/$S; cd $W/trial
for _ in 1 2 3 4 5 6; do git cat-file -e $H^{commit} 2>/dev/null && break; timeout 30 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 2; done; git update-ref refs/t/F $H
git log --format='%h %p | %s' $A..$H | cut -c1-140; git diff --stat -M $A $H | cut -c1-140
python3 $L/same.py $H $A $O $L/own-$S | cut -c1-300
for p in $(sed 's#^//##; s#:.*##' $L/own-$S/rest.txt | sort -u); do d=$(git diff -U0 $A $H -- $p/BUILD.bazel | grep -E '^[-+] ' || true); echo "$p/BUILD.bazel:"; echo "$d"; echo "$d" | grep -vE '^[-+] +"[a-z0-9_]+\.go",$' | grep . && { echo "MORE THAN SOURCE NAMES"; exit 1; } || true; done
cp $O/tests.txt $O/exclusive.txt $O/requires-docker.txt $O/requires-userns.txt $L/own-$S/
timeout 60 python3 $L/prep3.py $H $L/own-$S 5 | grep -E '^(accounted|parts|first|list)' | cut -c1-200; cp $L/cba315ef/gh?.lst $D/; echo 1 > $D/slots; : > $D/seen-red
python3 $W/stage-cs.py $H d4d2046cb8bf88bddd7171798a3f9d19d4a55274 | tail -1; touch $D/go-all $D/ready; echo READY $S
