apply_proof reverse "$reverse_tree"
(cd scripts/search-measure && python3 -B - <<'PY'
import io
import unittest
from unittest.mock import patch

names = (
 'quality_leave_out_test.LeaveOutGateTest.test_disabling_placement_grade_check_spends_a_counted_gate',
 'quality_leave_out_test.LeaveOutGateTest.test_placement_reverse_control_refuses_missing_rank_50_before_publication',
 'quality_leave_out_test.LeaveOutGateTest.test_placement_reverse_control_follows_the_frozen_gate_and_counts_no_run',
 'quality_leave_out_test.LeaveOutGateTest.test_placement_reverse_grade_check_takes_ten_after_owner_exclusion',
 'quality_leave_out_test.LeaveOutGateTest.test_placement_reverse_grade_check_ignores_left_out_queries_and_unused_hits',
 'quality_leave_out_test.LeaveOutGateTest.test_copy_preserves_a_failing_gate_when_the_reverse_control_refuses',
 'copy_run_test.ScoringJoinTest.test_placement_copy_withholds_answers_when_the_scorer_refuses_without_a_verdict',
 'quality_score_test.ScoreCommandTest.test_owner_comparison_folds_case_without_rewriting_judgment_keys',
)
with patch('score_set.require_placement_reverse_grades'):
    out = io.StringIO()
    result = unittest.TextTestRunner(verbosity=2, stream=out).run(unittest.defaultTestLoader.loadTestsFromName(names[1]))
    assert result.testsRun == 1 and not result.skipped and not result.wasSuccessful(), out.getvalue()
    assert 'Failed to import' not in out.getvalue() and 'has no attribute' not in out.getvalue(), out.getvalue()
    print('NEGATIVE missing grade preflight', len(result.failures), len(result.errors), flush=True)
    print(out.getvalue(), end='')
result = unittest.TextTestRunner(verbosity=2).run(unittest.defaultTestLoader.loadTestsFromNames(names))
assert result.testsRun == len(names) and not result.skipped and result.wasSuccessful(), result
PY
)
run_bazel test --config=ci --nocache_test_results --jobs=4 --test_output=errors --build_event_json_file="$proof/reverse.bep" --nobuild_event_json_file_path_conversion \
  //scripts/search-measure:unittest_copy_test //scripts/search-measure:unittest_judge_test //scripts/search-measure:unittest_measure_test
python3 -B "$RT_INPUTS/check-bep.py" "$proof/reverse.bep" //scripts/search-measure:unittest_copy_test //scripts/search-measure:unittest_judge_test //scripts/search-measure:unittest_measure_test
git diff-files --quiet
apply_proof composition "$composition_tree"
run_bazel test --config=ci --nocache_test_results --jobs=4 --test_output=errors --build_event_json_file="$proof/composition.bep" --nobuild_event_json_file_path_conversion \
  //packages/envoy/scripts:corpus_copy_test //scripts/search-measure:unittest_copy_test //scripts/search-measure:unittest_judge_test //scripts/search-measure:unittest_measure_test
python3 -B "$RT_INPUTS/check-bep.py" "$proof/composition.bep" //packages/envoy/scripts:corpus_copy_test //scripts/search-measure:unittest_copy_test //scripts/search-measure:unittest_judge_test //scripts/search-measure:unittest_measure_test
git diff-files --quiet
printf 'PROOF_REVIEWED_REVERSE %s %s\n' "$reverse_tree" "$composition_tree"
