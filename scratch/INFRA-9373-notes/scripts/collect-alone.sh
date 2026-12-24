#!/usr/bin/env bash
# collect-alone.sh <name>...: downloads each alone run's artifacts (jobs-alone/<name>.runner) and
# prints its run id, build status, each label's status and time, and the failing tests' first
# error lines.
set -uo pipefail
O=/legion/scratch/tmp/impl/merge2/jobs-alone
for name in "$@"; do
  echo "== $name"
  uri=$(grep -o 'gs://<build-bucket>/out/legion/[^ ]*/pod.log' "$O/$name.runner" 2>/dev/null | head -1 | sed 's|/pod.log$|/artifacts.tar.gz|')
  [[ -n $uri ]] || { tail -3 "$O/$name.runner"; continue; }
  echo "run: ${uri%/artifacts.tar.gz}"
  mkdir -p "$O/$name.art"
  [[ -f $O/$name.art/a.tgz ]] || gcloud storage cp --quiet "$uri" "$O/$name.art/a.tgz" >/dev/null 2>&1
  tar -xzf "$O/$name.art/a.tgz" -C "$O/$name.art" 2>/dev/null
  L=$O/$name.art/out/labels
  cat "$L/build-status.txt" 2>/dev/null
  if [[ -s $L/attempts.tsv ]]; then cat "$L/attempts.tsv"; else grep -a -E '^//[^ ]+ +(PASSED|FAILED|TIMEOUT|NO STATUS|FAILED TO BUILD)' "$L/bazel.log" 2>/dev/null; fi
  grep -a -E $'^\x0f' "$L/bazel.log" 2>/dev/null | tr -d '\017' | sed 's/^\s*//' | cut -c1-300 | head -8
  cat "$L/patches-applied.txt" 2>/dev/null | head -3
  tr -d '\026' <"$L/bazel.log" 2>/dev/null | grep -a -E -- '^\s*--- (FAIL|PASS|SKIP): Test' | sed 's/^\s*//' | sort | uniq | head -30
done
