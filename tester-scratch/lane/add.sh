#!/usr/bin/env bash
# add.sh <full head> <pull request> <part> <cpus>: one more part of a head, as soon as room.py allows it.
export LEGION_REMOTE_TEST_SRC_BUNDLE=off
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 D=$W/lane/${1:0:8} p=$3 a=(); m=32Gi; [ $4 -gt 8 ] && m=48Gi; until [ -s $D/parts/$p.txt ]; do sleep 1; done
until r=$(timeout 40 python3 $W/lane/room.py); do echo "$(date -u +%T) waits before $p: $r" >> $D/starts; [ -e $D/stop ] && exit 0; sleep 12; done
while read -r x; do a+=(--bazel "$x"); done < $D/parts/$p.txt; echo "$(date -u +%T) start $p, ${#a[@]} words: $r" | tee -a $D/starts
"$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus $4 --mem $m --work-disk 128Gi --test-disk 12Gi --deadline 10800 --expect-secs 2400 --title "INFRA-9586 #$2 part $p" --out $D/logs/$p.log --tail 60 "${a[@]}" > $D/logs/$p.launch 2>&1; echo "exit $? at $(date -u +%T)" | tee -a $D/logs/$p.launch; grep -aE '^Executed' $D/logs/$p.log | tail -1; grep -aE '^//.*(FAILED|TIMEOUT|NO STATUS)' $D/logs/$p.log | cut -c1-140
