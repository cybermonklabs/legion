#!/usr/bin/env bash
set -euo pipefail

case ${1-} in
  --list)
    printf '%s\n' judge copy measure leave_out quality
    exit 0
    ;;
  judge)
    modules=(quality_judge_test)
    ;;
  copy)
    modules=(copy_frames_test copy_run_test copy_run_job_test copy_rates_test
             copy_token_test copy_cache_test copy_coverage_test)
    ;;
  measure)
    modules=(pg_test stream_test measure_test)
    ;;
  leave_out)
    modules=(quality_leave_out_test)
    ;;
  quality)
    modules=(quality_run_test quality_score_test quality_rerank_test quality_outcome_test
             quality_gate_test quality_output_test quality_candidates_test dispatch_read_test)
    ;;
  *)
    echo 'usage: unittest.test.sh --list | judge | copy | measure | leave_out | quality' >&2
    exit 2
    ;;
esac

cd scripts/search-measure
exec python3 -B -m unittest -v "${modules[@]}"
