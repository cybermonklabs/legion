#!/bin/bash
# jobend.sh <name>: wait for the Job of a run whose launcher stopped, either way, then read its log
cd /legion/scratch/tmp/rq; n=$1; J=$(grep -aoE 'job builds/legion-rt-[a-z0-9]+' $n.out | tail -1 | sed 's#job builds/##'); R=$(grep -aoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' $n.out | tail -1)
K="kubectl --context theorem-multikueue -n builds"; echo "$n job $J run $R"
for k in $(seq 200); do s=$(timeout 40 $K get job $J -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}' 2>&1); grep -qE '(Complete|Failed)=True|NotFound' <<<"$s" && break; /bin/sleep 15 || read -t 15 < <(:); done; echo "$s" | cut -c1-200
for k in 1 2 3 4 5 6; do timeout 200 gcloud storage cp gs://BUCKET/out/legion/$R/pod.log $n.log >/dev/null 2>&1 && break; done; ls -la $n.log; python3 -I fails.py $n.log | head -60 | cut -c1-300; grep -aoE 'LEGION_REMOTE_TEST_EXIT=[0-9]+' $n.log | tail -1
