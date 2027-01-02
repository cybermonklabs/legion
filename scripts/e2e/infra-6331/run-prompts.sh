#!/usr/bin/env bash
# run-prompts.sh <HEAD> <results dir>
# c-one-file and c-stalled-work at HEAD, and the c-one-file negative control at main 398b70c6,
# as two build Jobs in parallel. Results: <results dir>/prompts-{head,398b70c6}.*
set -euo pipefail
. "$(dirname "$0")/lib.sh"
HEAD=${1:-}
require_head "$HEAD"
res=${2:?give a results directory}
submit_job "$HEAD" prompts-head "$res" "bash /work/tmp/drivers/job-prompts.sh head" --mem 8Gi --deadline 3600 &
submit_job 398b70c60159342a5175dc81bf6a27d3dfde8aac prompts-398b70c6 "$res" "bash /work/tmp/drivers/job-prompts.sh 398b70c6" --mem 8Gi --deadline 3600 &
wait
for name in prompts-head prompts-398b70c6; do
  printf '%-20s legion-remote-test exit %s\n' "$name" "$(cat "$res/$name.exit")"
done
