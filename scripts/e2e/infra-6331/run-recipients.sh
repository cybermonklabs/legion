#!/usr/bin/env bash
# run-recipients.sh <HEAD> <results dir>
# c-write-recipients at HEAD in one build Job (job-recipients.sh): the check arm and its seven
# controls, one after another. Results: <results dir>/recipients.{log,stdout,exit,artifacts-url},
# recipients.artifacts.tar.gz and its unpacked copy in <results dir>/recipients/.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
HEAD=${1:-}
require_head "$HEAD"
res=${2:?give a results directory}
submit_job "$HEAD" recipients "$res" "bash /work/tmp/drivers/job-recipients.sh" \
  --class build-nosandbox-spot --mem 12Gi --work-disk 32Gi --deadline 5400
if [ -f "$res/recipients.artifacts.tar.gz" ]; then
  mkdir -p "$res/recipients"
  tar -xzf "$res/recipients.artifacts.tar.gz" -C "$res/recipients"
fi
printf 'recipients: legion-remote-test exit %s, artifacts %s\n' "$(cat "$res/recipients.exit")" \
  "$(cat "$res/recipients.artifacts-url" 2>/dev/null || echo none)"
summary=$(find "$res/recipients" -name arms-summary.txt 2>/dev/null | head -n 1)
[ -z "$summary" ] || cat "$summary"
