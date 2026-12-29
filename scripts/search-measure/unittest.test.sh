#!/usr/bin/env bash
set -euo pipefail

case ${1-} in
  --list)
    printf '%s\n' judge copy corpus measure quality
    exit 0
    ;;
  judge)
    modules=(quality_judge_test)
    ;;
  copy)
    modules=(copy_frames_test copy_run_test copy_run_job_test copy_rates_test
             copy_token_test copy_cache_test copy_coverage_test)
    ;;
  corpus)
    modules=("corpus_copy_test.CorpusCopyTest${2:+.$2}")
    ;;
  corpus-membership-repair)
    modules=(corpus_copy_test.CorpusMembershipRepairTest)
    ;;
  corpus-server)
    modules=("corpus_copy_test.CorpusServerTest${2:+.$2}")
    ;;
  measure)
    modules=(pg_test stream_test measure_test dispatch_read_test)
    ;;
  quality)
    modules=(quality_run_test quality_score_test quality_rerank_test quality_outcome_test
             quality_gate_test quality_leave_out_test quality_output_test quality_candidates_test)
    ;;
  *)
    echo 'usage: unittest.test.sh --list | judge | copy | corpus [method] | corpus-membership-repair | corpus-server [method] | measure | quality' >&2
    exit 2
    ;;
esac

cd scripts/search-measure
exec python3 -B -m unittest -v "${modules[@]}"
