#!/usr/bin/env bash
set -euo pipefail

case ${1-} in
  --list)
    printf '%s\n' judge measure quality sides gate_sides
    exit 0
    ;;
  judge)
    modules=(quality_judge_test)
    ;;
  measure)
    modules=(pg_test stream_test measure_test dispatch_read_test run_search_text_test)
    ;;
  quality)
    modules=(quality_run_test quality_score_test quality_rerank_test quality_outcome_test
             quality_gate_test quality_leave_out_test quality_output_test quality_candidates_test
             quality_dispatch_test)
    ;;
  sides)
    modules=(quality_sides_test.PairedRunTest quality_sides_test.SeparateRunsTest
             quality_sides_test.DateExclusionsTest quality_sides_test.MarkStateTest quality_sides_test.GoneTest
             quality_sides_test.ReadPaceTest)
    ;;
  gate_sides)
    modules=(quality_sides_test.GateSidesTest)
    ;;
  *)
    echo 'usage: unittest.test.sh --list | judge | measure | quality | sides | gate_sides' >&2
    exit 2
    ;;
esac

cd scripts/search-measure
exec python3 -B -m unittest -v "${modules[@]}"
