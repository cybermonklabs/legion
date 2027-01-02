#!/usr/bin/env bash
# run-inbound.sh <HEAD> <results dir>
# c-controller-inbound at HEAD in one build Job (job-inbound.sh): the control arm, then the candidate.
# Results: <results dir>/inbound.{log,stdout,exit,artifacts-url}, inbound.artifacts.tar.gz and its
# unpacked copy in <results dir>/inbound/.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
HEAD=${1:-}
require_head "$HEAD"
res=${2:?give a results directory}
# --omp installs the Oh My Pi the commit pins and sets LEGION_TEST_OMP, which rig.py starts.
submit_job "$HEAD" inbound "$res" "bash /work/tmp/drivers/job-inbound.sh" \
  --class build-nosandbox-spot --mem 12Gi --work-disk 32Gi --deadline 5400 --omp
if [ -f "$res/inbound.artifacts.tar.gz" ]; then
  mkdir -p "$res/inbound"
  tar -xzf "$res/inbound.artifacts.tar.gz" -C "$res/inbound"
fi
printf 'inbound: legion-remote-test exit %s, artifacts %s\n' "$(cat "$res/inbound.exit")" \
  "$(cat "$res/inbound.artifacts-url" 2>/dev/null || echo none)"
grep -h -E '^(arm |CONTROL_OUTCOME|CANDIDATE_OUTCOME)' "$res"/inbound/*/checkout.txt "$res"/inbound/checkout.txt 2>/dev/null || true
