#!/usr/bin/env bash
# finish-C.sh: waits for every part at 70242d50, fetches each archive, fills the three records.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); S=70242d50
for p in outbox mem infra labels main rest roll-exact; do for _ in $(seq 1 3000); do grep -q 'stored as gs' $W/logs/$S-$p.log 2>/dev/null && break; sleep 1; done; [ -d $W/arch/$S/$p ] || bash $W/fetch.sh $W/logs/$S-$p.log $W/arch/$S/$p | cut -c1-110; echo "$(date -u +%T) $p in"; done
timeout 280 python3 $W/rec/mkC.py | cut -c1-900; date -u +%T
