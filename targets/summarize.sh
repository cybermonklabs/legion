#!/usr/bin/env bash
# The table of the reached-targets run: one row a label of targets.tsv, in its order, from the
# results.tsv that each setup's job uploaded, or NOT RUN where no job left a row for the label. It
# writes summary.md and summary.tsv into <out dir>, adds the table to the job's step summary, and
# exits 1 unless every label PASSED.
#
# Usage: summarize.sh <artifacts dir> <targets.tsv> <out dir>   (with HEAD_COMMIT set)
set -euo pipefail

[ $# = 3 ] || { echo "usage: summarize.sh <artifacts dir> <targets.tsv> <out dir>" >&2; exit 2; }
artifacts=$1
targets=$2
out=$3
: "${HEAD_COMMIT:?the workflow names the tested commit in HEAD_COMMIT}"
[ -f "$targets" ] || { echo "summarize.sh: no $targets" >&2; exit 2; }
mkdir -p "$out"

declare -A rows=()
duplicates=()
if [ -d "$artifacts" ]; then
  while IFS= read -r -d '' results; do
    while IFS=$'\t' read -r label rest; do
      [ "$label" != label ] || continue
      if [ -n "${rows[$label]:-}" ]; then
        duplicates+=("$label")
      fi
      rows[$label]=$rest
    done < "$results"
  done < <(find "$artifacts" -name results.tsv -print0 | sort -z)
fi

failed=0
printf 'label\tsetup\tresult\tstatus\tattempts\tduration\tbazel_exit\twall_seconds\tallocator_retries\tdetail\n' > "$out/summary.tsv"
{
  echo "## Row 113 reached targets at $HEAD_COMMIT"
  echo
  echo "| Target | Setup | Result | Attempts | Test duration | Bazel exit | Wall s | Allocator retries | Detail |"
  echo "| --- | --- | --- | --- | --- | --- | --- | --- | --- |"
} > "$out/summary.md"
while IFS=$'\t' read -r setup label; do
  row=${rows[$label]:-}
  if [ -z "$row" ]; then
    row=$(printf '%s\tFAILED\tNOT_RUN\t-\t-\t-\t-\t-\tno job of setup %s left a result for it' "$setup" "$setup")
  fi
  printf '%s\t%s\n' "$label" "$row" >> "$out/summary.tsv"
  IFS=$'\t' read -r ran_setup result _ attempts duration status wall retries detail <<< "$row"
  [ "$result" = PASSED ] || failed=1
  echo "| \`$label\` | $ran_setup | $result | $attempts | $duration | $status | $wall | $retries | ${detail//|/\\|} |" >> "$out/summary.md"
done < <(awk -F'\t' '!/^#/ && NF == 2' "$targets")
if [ "${#duplicates[@]}" -gt 0 ]; then
  echo >> "$out/summary.md"
  echo "More than one job left a result for: ${duplicates[*]}" >> "$out/summary.md"
  failed=1
fi
cat "$out/summary.md"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  cat "$out/summary.md" >> "$GITHUB_STEP_SUMMARY"
fi
exit "$failed"
