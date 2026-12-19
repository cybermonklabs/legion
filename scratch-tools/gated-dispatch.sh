#!/usr/bin/env bash
# Dispatches ci.yaml on <ref> with daily-comparison and job <job> at the first minute both of
# GRAPH's conditions hold, read live in the same command as the dispatch: no queued merge_group
# run, and no queued job in a run of a force-march/ or train branch.
#   gated-dispatch.sh <ref> <job> [minutes]
set -uo pipefail
ref=$1 job=$2 minutes=${3:-55}
repo=cybermonklabs/legion
clear() {
  local queued busy run
  queued=$(gh api "repos/$repo/actions/runs?event=merge_group&status=queued&per_page=1" --jq '.total_count') || return 1
  [ "$queued" = 0 ] || { echo "$(date -u +%H:%M:%S) $queued queued merge_group runs"; return 1; }
  for status in queued in_progress; do
    for run in $(gh api "repos/$repo/actions/runs?status=$status&per_page=100" \
      --jq '.workflow_runs[] | select(.head_branch | test("^force-march/|train")) | .id'); do
      busy=$(gh api "repos/$repo/actions/runs/$run/jobs?per_page=100" --jq '[.jobs[] | select(.status=="queued")] | length') || return 1
      [ "$busy" = 0 ] || { echo "$(date -u +%H:%M:%S) train run $run has $busy queued jobs"; return 1; }
    done
  done
}
for _ in $(seq 1 "$minutes"); do
  if clear; then
    echo "clear at $(date -u +%H:%M:%S); dispatching $job on $ref"
    gh workflow run ci.yaml -R "$repo" --ref "$ref" -f daily-comparison=true -f job="$job"
    exit $?
  fi
  sleep 60
done
echo "not clear by $(date -u +%H:%M:%S); nothing dispatched"
exit 1
