# shellcheck shell=bash
# One hosted machine, one pass after another; each pass starts with no server and no outputs.
all=$RUNNER_TEMP/all-targets.txt
printf '//...\n' > "$all"
step=$trial/step.sh
pass 1-main pull_request 0 "$step" "$all"
pass 2-main-sampled pull_request 30 "$step" "$all"
pass 3-discard pull_request 30 "$step" "$all" --discard_analysis_cache
pass 4-notrack pull_request 30 "$step" "$all" --notrack_incremental_state
pass 5-push-main push 30 "$step" "$all"
pass 6-push-discard push 30 "$step" "$all" --discard_analysis_cache
pass 7-discard-after-analysis pull_request 30 "$step" "$all" \
  '--discard_analysis_cache --noexperimental_merged_skyframe_analysis_execution'
