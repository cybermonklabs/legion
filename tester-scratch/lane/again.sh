#!/usr/bin/env bash
# again.sh <full head> <pull request> <part> <cpus>: add.sh, once more (up to 8 times) while the build manager gave no answer and so no Job of the part ever ran.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); D=$W/lane/${1:0:8}; i=0
while [ $i -lt 8 ]; do i=$((i+1)); bash $W/lane/add.sh "$@"; f=$D/logs/$3.launch
 if grep -q '^exit 70' $f && ! grep -q 'placed the Job\|attempt [0-9]*: pod' $f; then cp $f $D/logs/$3.launch.failed$i; echo "$(date -u +%T) $3: the manager did not take it, try $((i+1))" | tee -a $D/starts; [ -e $D/stop ] && exit; sleep $((RANDOM%5+3)); else exit; fi; done
