#!/usr/bin/env bash
# Prints the queued jobs of merge-group runs of cybermonklabs/legion's ci.yaml; exits 1 when one waits.
set -uo pipefail
waiting=0
for status in queued in_progress; do
  for run in $(gh api "repos/cybermonklabs/legion/actions/runs?event=merge_group&status=$status&per_page=50" --jq '.workflow_runs[].id'); do
    jobs=$(gh api "repos/cybermonklabs/legion/actions/runs/$run/jobs?filter=latest&per_page=100" --jq '[.jobs[] | select(.status=="queued" or .status=="waiting" or .status=="pending")] | length')
    if [ "${jobs:-0}" -gt 0 ]; then
      echo "merge-group run $run has $jobs queued jobs"
      waiting=1
    fi
  done
done
[ "$waiting" -eq 0 ] && echo "no merge-group job waits"
exit "$waiting"
