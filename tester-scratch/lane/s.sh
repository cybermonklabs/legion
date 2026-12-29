#!/usr/bin/env bash
# s.sh <full S>: the scratch commit S = M8 + #16010: the vets and outbox's medium tests each on a machine of their own, the rest behind them; the same on GitHub.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1; S=${H:0:8}; E=$L/$S; mkdir -p $E/parts $E/logs; touch $E/seen
p() { f=$E/parts/$1.txt; shift; printf '%s\n' "$@" > $f; }
p v1 //packages/envoy:go_vet_linux //packages/envoy:go_vet_darwin //packages/envoy:code_rules_vet
p d1 //packages/daemon:go_vet_darwin //packages/daemon:go_vet_e2e //packages/daemon/cmd/legiond:legiond_test
O=//packages/envoy/internal/dispatch/outbox; p o1 $O:outbox_test $O:outbox_test_shard_2 $O:outbox_expects_reply_test
p gc $(grep -h '^//packages/envoy/internal/dispatch/graphcensus' $L/302d4701/parts/gc.txt)
p z1 //:gazelle_test //packages/envoy/internal/orbitimports:orbitimports_test
grep -h '^//packages/daemon/internal/daemon:' $L/80c201f9/parts/*.txt /legion/scratch/tmp/m-before-e888.txt | sort -u > $E/parts/dd.txt
grep -h '^//packages/envoy/internal/dispatch/api:' $L/302d4701/parts/a1.txt | sort -u > $E/parts/a1.txt; wc -l $E/parts/*.txt
( cd "$LEGION_WORKSPACE"; for g in v1 d1 o1 z1; do timeout 40 legion gh workflow run test-target.yaml -R cybermonklabs/legion --ref main -f tested_sha=$H -f labels="$(tr '\n' ' ' < $E/parts/$g.txt)" -f evidence=target-exit -f request_id="infra9586-$g-$S" 2>&1 < /dev/null | grep -oE 'runs/[0-9]+|rror.*' | sed "s/^/$g /" | tee -a $E/gh.runs; done )
for g in v1 z1 o1 d1; do bash $L/again.sh $H 15475 $g 16 & sleep 4; done
for _ in $(seq 1 60); do n=0; for g in v1 o1 d1 z1; do grep -q 'placed the Job\|attempt [0-9]*: pod' $E/logs/$g.launch 2>/dev/null && n=$((n+1)); done; [ $n = 4 ] && break; sleep 4; done
bash $L/again.sh $H 15475 dd 16 & sleep 4; bash $L/again.sh $H 15475 a1 16 & sleep 4; bash $L/again.sh $H 15475 gc 16 & wait; echo "$(date -u +%T) all ended"
