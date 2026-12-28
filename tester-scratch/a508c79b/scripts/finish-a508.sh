#!/usr/bin/env bash
# finish-a508.sh: once both jobs at a508c79b end, fetches them, checks every named test, writes the four records and posts them if nothing is missing or failed.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); S=a508c79b; H=a508c79b3e4d1f537cd0e71068cef85b9d7b0d95
for _ in $(seq 1 1500); do grep -q 'stored as gs' $W/logs/$S-late.log 2>/dev/null && grep -q 'stored as gs' $W/logs/$S-labels.log 2>/dev/null && break; sleep 1; done
for p in late labels; do grep -q 'stored as gs' $W/logs/$S-$p.log || { echo "$p has not ended"; exit 1; }; [ -d $W/arch/$S/$p ] || bash $W/fetch.sh $W/logs/$S-$p.log $W/arch/$S/$p | cut -c1-110; done
grep -hE '^(OK|BAD)|^      |tester: ' $W/logs/$S-{late,labels}.log | cut -c1-300
timeout 250 python3 $W/rec/mka508.py $H > $W/finish-a508.out 2>&1; cut -c1-260 $W/finish-a508.out
grep -q '^BAD \[\] 0' $W/finish-a508.out && grep -q '^corder-nc' $W/finish-a508.out || { echo 'NOT RECORDED'; exit 1; }
grep -c STUB $W/rec/*-$S.txt | grep -v ':0' && { echo 'stub in a record'; exit 1; }
bash $W/record.sh $H; date -u +%T
