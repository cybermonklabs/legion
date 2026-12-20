#!/usr/bin/env bash
# Scratch (INFRA-8856): dispatches ci.yaml on <ref> with daily-comparison and job <job> at the first
# minute INFRA-6469's rule of 09:29Z holds (dispatch://INFRA-6469/comment/0ee2b3b2-b922-4953-8652-eeaa58d6c11f),
# read live in the same command as the dispatch:
#   - no group run queued or running: a ci.yaml run of a merge_group, a push on automation/merge-bot/**,
#     or a run on a force-march/ or train branch;
#   - no named dispatch of ci.yaml, from any tree, queued or running.
# A run queued for more than a day with no job holds no runner and does not count.
#   gated-dispatch.sh <ref> <job> [minutes]
set -uo pipefail
ref=$1 job=$2 minutes=${3:-120}
repo=cybermonklabs/legion
# The runs of ci.yaml that block a named dispatch, each as "<id> <why>".
blocking() {
  local since
  since=$(date -u -d '1 day ago' +%Y-%m-%dT%H:%M:%SZ)
  for status in queued in_progress; do
    gh api "repos/$repo/actions/workflows/ci.yaml/runs?status=$status&per_page=100" --jq "
      .workflow_runs[]
      | select(.status == \"in_progress\" or .created_at > \"$since\")
      | if .event == \"merge_group\" then \"\(.id) merge_group\"
        elif .event == \"push\" and (.head_branch | startswith(\"automation/merge-bot/\")) then \"\(.id) merge-bot push\"
        elif (.head_branch | test(\"^force-march/|train\")) then \"\(.id) train \(.head_branch)\"
        elif .event == \"workflow_dispatch\" then \"\(.id) dispatch on \(.head_branch)\"
        else empty end" || return 2
  done
}
for _ in $(seq 1 "$minutes"); do
  found=$(blocking)
  status=$?
  if [ "$status" = 0 ] && [ -z "$found" ]; then
    echo "clear at $(date -u +%H:%M:%S); dispatching $job on $ref"
    gh workflow run ci.yaml -R "$repo" --ref "$ref" -f daily-comparison=true -f job="$job"
    exit $?
  fi
  echo "$(date -u +%H:%M:%S) not clear: ${found//$'\n'/; }"
  sleep 60
done
echo "not clear by $(date -u +%H:%M:%S); nothing dispatched"
exit 1
