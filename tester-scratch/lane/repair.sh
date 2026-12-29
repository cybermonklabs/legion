#!/usr/bin/env bash
export LEGION_REMOTE_TEST=/legion/scratch/tmp/infra9586-tester-next-XAoNBp/launcher/legion-remote-test.sh; [ -s "$LEGION_REMOTE_TEST" ] || exit 69
# repair.sh <part>: a part of d0a6901a above the limit of Pods, by INFRA-6722's yes of 05:37Z for two Jobs (v1, d1) as part of main's repair; the disks still count.
export LEGION_REMOTE_TEST_SRC_BUNDLE=off
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=d0a6901afe93e58f538f5be93ab28c0f2bd13732; D=$W/lane/d0a6901a; p=$1; case $p in v1|d1) ;; *) exit 64;; esac
g=$(timeout 40 python3 $W/lane/room.py | grep -oE 'disks [0-9]+' | grep -oE '[0-9]+'); [ -n "$g" ] && [ "$g" -lt 52000 ] || { echo "disks: '$g'"; exit 65; }
a=(); while read -r x; do a+=(--bazel "$x"); done < $D/parts/$p.txt
i=0; while [ $i -lt 6 ]; do i=$((i+1)); echo "$(date -u +%T) start $p, try $i, disks $g" | tee -a $D/starts
"$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus 16 --mem 48Gi --work-disk 128Gi --test-disk 12Gi --deadline 10800 --expect-secs 2400 --title "INFRA-9586 #15475, main's repair #16010, part $p" --out $D/logs/$p.log --tail 5 "${a[@]}" > $D/logs/$p.launch 2>&1; echo "exit $? at $(date -u +%T)" | tee -a $D/logs/$p.launch
grep -q 'placed the Job\|attempt [0-9]*: pod' $D/logs/$p.launch && break; cp $D/logs/$p.launch $D/logs/$p.launch.failed$i; sleep 3; done
grep -aE '^Executed' $D/logs/$p.log | tail -1; grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' $D/logs/$p.log | cut -c1-140 | sort -u
