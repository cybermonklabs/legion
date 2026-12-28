#!/usr/bin/env bash
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); S=80176d9f
for p in rest labels3; do for _ in $(seq 1 1500); do grep -q 'stored as gs' $W/logs/$S-$p.log 2>/dev/null && break; sleep 1; done; [ -d $W/arch/$S/$p ] || bash $W/fetch.sh $W/logs/$S-$p.log $W/arch/$S/$p | cut -c1-120; done
timeout 200 python3 $W/rec/mkA.py | cut -c1-600; date -u +%T
