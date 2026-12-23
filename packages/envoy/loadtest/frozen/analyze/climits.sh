#!/usr/bin/env bash
# analyze/climits.sh <run dir>: the one report of c-limits, c-boot-read and c-v1-same over the four
# Jobs of the run's c-limits parts (climits-lv, -lb, -lh, -lc), once each has its end file: for each
# part the last Job that ended, its kept log and evidence (keep/<job>/) unpacked into
# analysis/climits/<job>/, then the limits harness's climits_report.py at LIMITS_SCRIPTS over the
# four. It prints the report and keeps it as analysis/climits/report.txt: each Job's copy, each
# check's verdict and the Job that gave it, the base's window beside the head's, and the control
# judge's key match of L-C's report against L-H's. Exits 3 while a part has no ended Job, else the
# report's status (1 when the key match fails or a report is missing).
set -uo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=../lib.sh
. "$here/lib.sh"
load_run "${1:-}"
: "${LIMITS_SCRIPTS:?run.conf names no LIMITS_SCRIPTS}"
scripts=$FROZEN/limits-scripts/$LIMITS_SCRIPTS
if [ ! -d "$scripts" ]; then
  tmp=$(mktemp -d "$FROZEN/limits-scripts.XXXXXX")
  git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git archive "$LIMITS_SCRIPTS" packages/envoy/loadtest/limits-job | tar -x -C "$tmp" || exit 1
  mkdir -p "$FROZEN/limits-scripts"
  mv -T "$tmp" "$scripts" 2> /dev/null || rm -rf "$tmp"
fi
out=$RUN/analysis/climits
mkdir -p "$out"
args=() waiting=()
for p in lv lb lh lc; do
  end=$(find "$RUN/ends" -name '*.json' -exec cat {} + 2> /dev/null |
    jq -s -c --arg id "climits-$p" 'map(select(.id == $id and .conditions != "misplaced")) | sort_by(.ended_at // "") | last // empty')
  if [ -z "$end" ]; then
    waiting+=("climits-$p")
    continue
  fi
  job=$(jq -r .job <<< "$end")
  dir=$out/$job
  if [ ! -d "$dir" ]; then
    mkdir -p "$dir.tmp"
    for f in "$RUN/keep/$job"/evidence/*.tar.gz; do
      [ -e "$f" ] && tar -xzf "$f" -C "$dir.tmp"
    done
    cp -f "$RUN/keep/$job"/evidence/verdicts-*.txt "$RUN/keep/$job/pod.log" "$dir.tmp/" 2> /dev/null
    mv "$dir.tmp" "$dir"
  fi
  name=L-${p:1:1}
  args+=(--part "${name^^}=$dir")
done
if [ "${#waiting[@]}" -gt 0 ]; then
  echo "CLIMITS-WAITING ${waiting[*]}: no ended Job yet"
  exit 3
fi
PYTHONDONTWRITEBYTECODE=1 python3 "$scripts/packages/envoy/loadtest/limits-job/climits_report.py" "${args[@]}" > "$out/report.txt.tmp"
status=$?
mv "$out/report.txt.tmp" "$out/report.txt"
cat "$out/report.txt"
exit "$status"
