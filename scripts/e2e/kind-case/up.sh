#!/usr/bin/env bash
# usage: up.sh DIR
#   Makes one issue on the system that kind-case.sh started, and waits until its implementer, a program that the launcher
#   runs, has read its task from Dispatch and holds a command.
set -euo pipefail
root=$(cd "$(dirname "$0")/../../.." && pwd)
dir=$1
runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
staging() { env STAGING_RUN_MANIFEST="$dir/manifest.json" "$AGENT_STAGING" read "$issue" "$1"; }

spec=$(mktemp)
trap 'rm -f "$spec"' EXIT
printf 'One agent takes its task and holds a command.\n' >"$spec"
runner create --case kind-case-up --spec-file "$spec" --plan-file "$root/scripts/e2e/agent-restart-texts/plan.md"
issue=$(jq -er .issue "$dir/manifest.json")
runner start
echo "$issue is started"
step=0
for _ in $(seq 1 180); do
  [ ! -s "$KIND_CASE_MODEL_LOG" ] ||
    step=$(jq -s --arg issue "$issue" 'map(select(.issue == $issue and .role == "implementer") | .step // 0) | max // 0' "$KIND_CASE_MODEL_LOG")
  [ "$step" -lt 2 ] || break
  sleep 5
done
if [ "$step" -lt 2 ]; then
  staging work || true
  echo "the implementer of $issue did not reach its second step within 15 minutes, its last step is $step"
  exit 1
fi
staging pod >"$dir/pod.json"
staging agents >"$dir/agents.json"
jq -c . "$dir/pod.json" "$dir/agents.json"
jq -e '.ready == true' "$dir/pod.json" >/dev/null || { echo "the launcher of $issue is not ready"; exit 1; }
jq -e 'map(select(.role == "implementer" and .processes > 0)) | length == 1' "$dir/agents.json" >/dev/null ||
  { echo "not one implementer of $issue runs"; exit 1; }
echo "the implementer of $issue read its task from Dispatch and holds a command"
