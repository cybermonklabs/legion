#!/usr/bin/env bash
# run-stack.sh <name> <lane>...: snapshots the workspace's diff of packages/envoy-client (the stack
# harness, its lanes, and the envoy-client BUILD file) and packages/claude-envoy as a patch on the
# integration head, and runs the named release-1 stack lanes on one 4-CPU build Job, one at a time
# after building them. Blocks until the Job ends; prints each lane's status and attempt time, and
# where the logs are.
set -euo pipefail
name=${1:?name}
shift
(($#)) || { echo "name at least one lane" >&2; exit 2; }
M=/legion/scratch/tmp/impl/merge2
W=/legion/workspaces/cybermonklabs/legion/infra-9373
H=73716c980e11bc878f8bf6865997ecdc1e8b62c7
O=$M/jobs-stack
mkdir -p "$O"
staged=$(mktemp -d)
/legion/scratch/tmp/impl/jjl -R "$W" diff --git --from "$H" --to @ packages/envoy-client packages/claude-envoy packages/pi-envoy packages/dispatch/e2e/agents-direct-post.e2e.ts >"$staged/stack-fix.patch"
if [[ -n "${CONTROL_PATCH:-}" ]]; then cat "$CONTROL_PATCH" >>"$staged/stack-fix.patch"; fi
printf '%s\n' "$@" >"$staged/lanes.txt"
cp "$staged/stack-fix.patch" "$O/$name.patch"
bash "$M/launch-sh2.sh" "$H" "$O" "$name" 'bash "$RT_INPUTS/stack-job.sh"' \
  "$M/stack-job.sh" "$staged/stack-fix.patch" "$staged/lanes.txt" "$M/bazel-shell-setup.sh" \
  -- --cpus 4 --request-limits --mem 16Gi --work-disk 96Gi || true
rm -rf "$staged"
tail -3 "$O/$name.runner"
uri=$(grep -o 'gs://<build-bucket>/out/legion/[^ ]*/pod.log' "$O/$name.runner" | head -1 | sed 's|/pod.log$|/artifacts.tar.gz|')
mkdir -p "$O/$name.art"
if [[ -n $uri ]] && gcloud storage cp --quiet "$uri" "$O/$name.art/a.tgz" >/dev/null 2>&1; then
  tar -xzf "$O/$name.art/a.tgz" -C "$O/$name.art"
  echo "run: ${uri%/artifacts.tar.gz}"
  cat "$O/$name.art/out/stack/build-status.txt" "$O/$name.art/out/stack/attempts.tsv" 2>/dev/null
  echo "logs: $O/$name.art/out/stack/ (bazel.log, <lane>.test.log, build.log)"
else
  echo "no artifacts at '$uri'; runner log: $O/$name.runner"
fi
