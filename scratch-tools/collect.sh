#!/usr/bin/env bash
# Scratch (INFRA-8856 c-key): what the trace reader reads beside the traces, from this job's own
# runner or container and Bazel output base. It judges nothing.
#
#   collect.sh <out dir>
set -uo pipefail

out=$1
{
  for key in output_base execution_root install_base bazel-testlogs bazel-bin; do
    echo "$key=$(bazel info --config=ci "$key")"
  done
  echo "RUNNER_TEMP=$RUNNER_TEMP"
  echo "HOME=$HOME"
  echo "GITHUB_WORKSPACE=$GITHUB_WORKSPACE"
  echo "identity_file=$RUNNER_TEMP/run-identity.env"
} > "$out/info.txt"
base=$(sed -n 's/^output_base=//p' "$out/info.txt")

mkdir -p "$out/host-runtime"
for file in "$base"/external/*/host-runtime.json; do
  [ -f "$file" ] && cp "$file" "$out/host-runtime/$(basename "$(dirname "$file")").json"
done
cat /proc/self/mountinfo > "$out/mountinfo.txt"
echo "resolv.conf resolves to $(readlink -f /etc/resolv.conf)" > "$out/name-service.txt"
# Each program a traced process ran, with its real path on this runner: an execve's path carries no
# -y name in the trace.
for trace in "$out"/*/trace.txt; do
  [ -f "$trace" ] && grep -oE ' execve\("[^"]+"' "$trace" | sed -E 's/^ execve\("//; s/"$//'
done | sort -u | while IFS= read -r path; do
  printf '%s\t%s\n' "$path" "$(readlink -f -- "$path" || echo "$path")"
done > "$out/realpaths.tsv"
# The runner key the tests read (bazel/rc/ci-test-env.bazelrc's LEGION_PLATFORM): its files, as
# the digest covers them.
mkdir -p "$out/platform"
.github/scripts/platform-identity.sh --manifest "$out/platform" > "$out/platform/identity.txt"
du -sh "$out"/*
