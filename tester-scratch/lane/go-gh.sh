#!/usr/bin/env bash
# go-gh.sh <full head>: the 26 labels that only GitHub can run, in four runs.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 D=$W/lane/${1:0:8}; cd "$LEGION_WORKSPACE"
for k in gh1 gh2 gh3 gh4; do timeout 25 legion gh workflow run test-target.yaml -R cybermonklabs/legion --ref main -f tested_sha=$H -f labels="$(cat $D/$k.lst)" -f evidence=target-exit -f request_id="infra9586-$k-${H:0:8}" 2>&1 | grep -oE 'runs/[0-9]+|rror.*' | tee -a $D/gh.runs; done
