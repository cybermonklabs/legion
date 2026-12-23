#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'Usage: bash %s --run-dir DIR --case CASE --issue ISSUE [--check-context CONTEXT]\n' "$0" >&2
  printf 'Cases: retro, merger, review-wait, required-check (requires --check-context)\n' >&2
  exit 2
}

run_dir='' case_name='' issue='' check=''
while (($#)); do
  (($# >= 2)) && [[ -n $2 ]] || usage
  case $1 in
    --run-dir) run_dir=$2 ;;
    --case) case_name=$2 ;;
    --issue) issue=$2 ;;
    --check-context) check=$2 ;;
    *) usage ;;
  esac
  shift 2
done
case $case_name in
  retro | merger | review-wait) ;;
  required-check) [[ -n $check ]] || usage ;;
  *) usage ;;
esac
[[ -n $run_dir && $issue =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || usage

for dir in snapshots snapshots/before snapshots/after; do
  [[ -d $run_dir/$dir && ! -L $run_dir/$dir ]] || {
    printf 'Missing or non-local evidence directory: %s\n' "$dir" >&2
    exit 1
  }
done
for file in snapshots/before/events.json outcome.json snapshots/after/steps.json; do
  [[ -f $run_dir/$file && -r $run_dir/$file && ! -L $run_dir/$file ]] || {
    printf 'Missing or unreadable local evidence file: %s\n' "$file" >&2
    exit 1
  }
done

module_dir=.
[[ ${BASH_SOURCE[0]} != */* ]] || module_dir=${BASH_SOURCE[0]%/*}/
# Replace the shell with jq. The checker needs no other program or runtime installation.
exec jq -ne -L "$module_dir" \
  --arg issue "$issue" --arg case "$case_name" --arg check "$check" \
  --slurpfile before "$run_dir/snapshots/before/events.json" \
  --slurpfile outcome "$run_dir/outcome.json" \
  --slurpfile after "$run_dir/snapshots/after/steps.json" '
    include "forward-role-staging-assertions";
    def reject($message): ($message + "\n") | halt_error(1);
    ($before[0] | before_sequence($issue)) as $baseline |
    if ($before | length) != 1 or $baseline == null then
      reject("Invalid event snapshot: snapshots/before/events.json")
    elif ($outcome | length) != 1 or ($outcome[0] | outcome_matches($issue; $case; $check; $baseline) | not) then
      reject("Outcome does not match the case after the baseline: outcome.json")
    elif ($after | length) != 1 or ($after[0] | steps_match($issue; $case) | not) then
      reject("Step snapshot does not match the case: snapshots/after/steps.json")
    else true end
  '
