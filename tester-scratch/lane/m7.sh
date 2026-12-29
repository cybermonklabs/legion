#!/usr/bin/env bash
# m7.sh <full head> <full main in it>: #15475's next head in three waves, each once the one before has its Jobs placed (or after 200 s), so that this pod's two processors carry the launches: (1) the 17 vets with gazelle_test and graphcensus, and the bus; (2) c-stream's ten with the faults, the drive, the labels; (3) the packages that both sides changed. outbox's long test last.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane H=$1 M=$2 S=${1:0:8}; E=$L/$S; mkdir -p $E/parts $E/logs $W/jobs/$S; cd $W/trial; F=/legion/scratch/tmp
for _ in $(seq 1 60); do git cat-file -e $H 2>/dev/null && break; timeout 45 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 2; done; echo "$(date -u +%T) have $S"; echo $M > $E/main
P=$L/80c201f9/parts; cp $P/v1.txt $P/b1.txt $P/o1.txt $P/o2.txt $P/c1.txt $E/parts/; { cat $P/v3.txt; echo //:gazelle_test; grep -h '^//packages/envoy/internal/dispatch/graphcensus:' $F/m-before-4e2d.txt $P/*.txt; } | sort -u > $E/parts/v3.txt; grep -v ':gazelle_test$' $P/a1.txt > $E/parts/a1.txt; { cat $P/w1.txt $P/n1.txt $P/n2.txt $P/p6.txt; grep -h '^//packages/pi-legion:' $P/f2.txt; } | sort -u | grep -vxFf $E/parts/v3.txt > $E/parts/w1.txt; wc -l $E/parts/*.txt
python3 $W/stage-cs.py $H $M && touch $E/staged
stop() { [ -e $E/stop ]; }; room() { until python3 $L/room.py >/dev/null; do stop && return 1; sleep 8; done; }
placed() { for _ in $(seq 1 50); do n=0; for f in "$@"; do grep -q 'placed the Job\|attempt [0-9]*: pod' $f 2>/dev/null && n=$((n+1)); done; [ $n = $# ] && break; stop && exit; sleep 4; done; echo "$(date -u +%T) wave placed $n of $#" >> $E/starts; }
for p in v1 v3 b1; do stop && exit; bash $L/again.sh $H 15475 $p 16 & sleep 5; done; placed $E/logs/{v1,v3,b1}.launch
if [ -e $E/staged ]; then room && { echo "$(date -u +%T) start c-stream's cases" >> $E/starts; LEGION_REMOTE_TEST_SRC_BUNDLE=off bash $W/launch-a.sh $S rest & sleep 5; for k in drive labels; do echo "$(date -u +%T) start $k" >> $E/starts; bash $W/dr/launch2.sh $H $M $k & sleep 5; done; }; placed $W/logs/$S-rest.launch1 $W/logs/$S-drive.launch $W/logs/$S-labels.launch; fi
for p in c1 a1 o1 w1; do stop && exit; bash $L/again.sh $H 15475 $p 16 & sleep 5; done; placed $E/logs/{c1,a1,o1,w1}.launch
stop && exit; bash $L/again.sh $H 15475 o2 16 & wait; echo "$(date -u +%T) all ended"
