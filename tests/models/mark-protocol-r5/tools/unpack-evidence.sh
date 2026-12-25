#!/usr/bin/env bash
# Writes the evidence that a round-5 Job's log carries (a base64 tar between =====BEGIN-EVIDENCE===== and
# =====END-EVIDENCE=====) to a directory, and prints the Job's summary lines.
# Usage: unpack-evidence.sh <job log> <directory>
set -u
log=$1 dir=$2
mkdir -p "$dir"
awk '/^=====BEGIN-EVIDENCE=====/{on=1; next} /^=====END-EVIDENCE=====/{on=0} on' "$log" | tr -d '\r\n' | base64 -d |
  tar -xzf - -C "$dir" || { echo "unpack-evidence: no evidence in $log" >&2; exit 1; }
cat "$dir/summary.txt"
