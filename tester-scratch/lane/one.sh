#!/usr/bin/env bash
# one.sh <full head> <name> <label>...: these labels at that head: in one Job of 8 CPUs where the page's two numbers allow one, else by test-target.yaml on GitHub.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1 N=$2 S=${1:0:8}; shift 2; mkdir -p $L/$S/logs; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
cd $W/trial; for _ in $(seq 1 12); do git cat-file -e $H^{commit} 2>/dev/null && break; timeout 30 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 3; done
if timeout 40 python3 $L/room.py; then a=(); for x in "$@"; do a+=(--bazel "$x"); done; echo "$(date -u +%T) Job for $N, $# labels"
  "$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus 8 --mem 32Gi --work-disk 96Gi --test-disk 12Gi --title "INFRA-9586 #15475 $N" --out $L/$S/logs/$N.log --tail 60 "${a[@]}" > $L/$S/logs/$N.launch 2>&1; echo "exit $? at $(date -u +%T)" | tee -a $L/$S/logs/$N.launch
  grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' $L/$S/logs/$N.log | grep -v ' PASSED' | cut -c1-140; grep -aE '^Executed' $L/$S/logs/$N.log | tail -1; grep -hoE "[0-9]{8}T[0-9]{6}Z-${H:0:12}-[0-9a-f]{4}" $L/$S/logs/$N.launch | sort -u
else cd "$LEGION_WORKSPACE"; echo "$(date -u +%T) GitHub for $N"; timeout 30 legion gh workflow run test-target.yaml -R cybermonklabs/legion --ref main -f tested_sha=$H -f labels="$*" -f evidence=target-exit -f request_id="infra9586-$N-$S" 2>&1 | grep -oE 'runs/[0-9]+|rror.*' | tee -a $L/$S/gh.runs; fi
