#!/usr/bin/env bash
# render.sh <seconds> <Complete|Failed> <gcs|cloudlog> [vanish|guard]: a stub Job for stub-test.sh,
# to $OUT. vanish: the manager forgets it at its end; guard: it stands for a run script whose CPU
# guard stops it off the named platform.
set -euo pipefail
run=""
[ "$3" != gcs ] || run=stubrun-$(date +%s%N)
jq -n --arg s "$1" --arg o "$2" --arg run "$run" --arg x "${4:-}" '{apiVersion: "batch/v1", kind: "Job",
  metadata: {generateName: "stub-", labels: (if $run == "" then {} else {"legion-remote-test/run": $run} end),
    annotations: {"stub/seconds": $s, "stub/outcome": $o, "stub/vanish": ($x == "vanish" | tostring), "stub/guard": ($x == "guard" | tostring)}},
  spec: {template: {metadata: {labels: {}}, spec: {containers: [{name: "run", resources: {requests: {cpu: "16"}, limits: {cpu: "16"}}}]}}}}' > "$OUT"
