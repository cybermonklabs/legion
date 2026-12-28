#!/usr/bin/env bash
# ready-load.sh: ready-sample.sh with CPU load beside it.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); L=()
for _ in $(seq 1 $(( $(nproc) < 8 ? $(nproc) : 8 ))); do timeout 200 python3 -c 'while True: pass' & L+=($!); done
bash $N/ready-sample.sh; kill "${L[@]}" 2>/dev/null; echo LOAD DONE
