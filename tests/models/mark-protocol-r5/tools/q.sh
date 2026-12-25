#!/usr/bin/env bash
# Runs the pinned Quint 0.35.0 by path, one process at a time, and appends the command,
# its exit status and its wall time to the scratch command log.
# Usage: q.sh <log-label> <quint arguments...>
tools_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=${tools_dir%/tools}
label=$1
shift
while pgrep -f 'go test|bazel|quint-linux|quint_evaluator' >/dev/null 2>&1; do
  printf 'q.sh: another heavy run is going; waiting 60s\n' >&2
  sleep 60
done
export QUINT_HOME="$tools_dir/quint-home"
mkdir -p "$scratch/logs"
out="$scratch/logs/$label.out"
start=$(date +%s)
"$tools_dir/quint-linux-amd64" "$@" >"$out" 2>&1
status=$?
end=$(date +%s)
printf '%s\t%s\texit=%d\t%ds\tquint %s\n' "$(date -u +%FT%TZ)" "$label" "$status" "$((end - start))" "$*" >>"$scratch/logs/commands.tsv"
cat "$out"
printf 'q.sh: %s exit=%d (%ds)\n' "$label" "$status" "$((end - start))"
exit "$status"
