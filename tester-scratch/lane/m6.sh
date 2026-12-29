#!/usr/bin/env bash
# m6.sh <full head> <full main in it>: #15475's next head, all at once, the joined file's tests first: the bus with natsgrant, legacycap and the import rule; c-stream's ten cases with the planted faults; the three deciding vets; outbox; cmd/dispatch; the API with the rules that read every Go file; the drive of real listeners; the other vets and outbox's long test last.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane H=$1 M=$2 S=${1:0:8}; E=$L/$S; mkdir -p $E/parts $E/logs $W/jobs/$S; cd $W/trial
for _ in $(seq 1 60); do git cat-file -e $H 2>/dev/null && break; timeout 45 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 2; done; echo "$(date -u +%T) have $S"; echo $M > $E/main
cp $L/ff0fdc2e/parts/01.txt $E/parts/b1.txt; printf '//packages/envoy:%s\n' go_vet_linux go_vet_darwin code_rules_vet > $E/parts/v1.txt; cp $L/7ad9d627/parts/o1.txt $L/7ad9d627/parts/o2.txt $E/parts/
cat $L/a0dd70ae/parts/c1.txt > $E/parts/c1.txt; { cat $L/129c3d98/parts/a1.txt; grep -E '^//packages/envoy/(internal/store|infra/core|internal/testnats):' /legion/scratch/tmp/m-before-J.txt; } | grep -v orbitimports | sort -u > $E/parts/a1.txt
cat $L/129c3d98/parts/v3.txt | grep -v ':go_vet_darwin$' > $E/parts/v3.txt; echo //packages/envoy:go_vet_darwin_tag_sets >> $E/parts/v3.txt; echo //packages/daemon:go_vet_darwin >> $E/parts/v3.txt; echo //packages/envoy/infra:go_vet_darwin >> $E/parts/v3.txt; sort -u -o $E/parts/v3.txt $E/parts/v3.txt; wc -l $E/parts/*.txt
python3 $W/stage-cs.py $H $M && touch $E/staged
( until [ -e $E/staged ]; do sleep 1; done; until python3 $L/room.py >/dev/null; do [ -e $E/stop ] && exit; sleep 8; done; echo "$(date -u +%T) start c-stream's cases" >> $E/starts; LEGION_REMOTE_TEST_SRC_BUNDLE=off bash $W/launch-a.sh $S rest ) &
cp $L/4e2d1431/parts/w1.txt $E/parts/w1.txt; for p in v1 b1 v3 o1 c1 a1 w1; do [ -e $E/stop ] && exit; bash $L/again.sh $H 15475 $p 16 & sleep 8; done
( until [ -e $E/staged ]; do sleep 1; done; sleep 20; until python3 $L/room.py >/dev/null; do [ -e $E/stop ] && exit; sleep 8; done; echo "$(date -u +%T) start the drive" >> $E/starts; bash $W/dr/launch.sh $H $M ) &
sleep 15; for p in o2; do [ -e $E/stop ] && exit; bash $L/again.sh $H 15475 $p 16 & sleep 8; done
wait; echo "$(date -u +%T) all ended"
