#!/usr/bin/env bash
# now.sh <full head> <full earlier head> <directory of its list>: from a SHA to the file ready.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1 S=${1:0:8}; cd $W/trial
for _ in $(seq 1 12); do git cat-file -e $H^{commit} 2>/dev/null && break; timeout 30 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 3; done
python3 $L/safe.py $H $2 $3 $L/own-$S | cut -c1-300; python3 $L/now.py $H $L/own-$S; touch $L/$S/ready; echo "$(date -u +%T) READY $S"
