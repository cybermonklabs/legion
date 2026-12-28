set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
report_dir=$(mktemp -d)
TMPDIR="$report_dir" bash packages/envoy/scripts/corpus-copy.test.sh
python3 -B - "$report_dir" <<'PY'
import io
import json
from pathlib import Path
import sys
from unittest.mock import patch
sys.path.insert(0, 'scripts/search-measure')
import copy_frames
import copy_run as submitter
import copy_run_job as worker

report, = Path(sys.argv[1]).glob('*/report')
rows = [json.loads(s) for s in report.read_text().splitlines()]
phases = {row['part']: row for row in rows if row['kind'] == 'timing'}
assert rows and {'labels', 'projections'} <= phases.keys(), len(rows)
for missing in ('labels', 'projections'):
    with patch.object(worker, 'RESTORE_PARTS', tuple(stage for stage in worker.RESTORE_PARTS if stage != missing)):
        try:
            worker.public_frame('restore', report=worker.public_restore(phases[missing]))
        except worker.OutputRefused as error:
            assert str(error) == 'restore part: expected a recognized value', error
        else:
            raise AssertionError(missing)
    print('NEGATIVE actual corpus report missing allowed step', missing)
frames = [worker.public_frame('restore', report=worker.public_restore(row)) for row in rows]
assert len(frames) == len(rows) and frames[-1]['report']['kind'] == 'restore_seconds'
assert all(phases[step]['status'] == 0 for step in ('labels', 'projections'))
stream = io.StringIO()
writer = copy_frames.FrameWriter(stream)
for frame in frames:
    writer.write(frame)
writer.end()
stream.seek(0)
received = copy_frames.read_frames(stream)

def restored_timings():
    rows = [submitter.PublicOutput().record(submitter._public_restore(frame['report'])) for frame in received]
    return {row['part']: (row['seconds'], row['status']) for row in rows if row['kind'] == 'timing'}

for part in ('labels', 'projections'):
    expected = (phases[part]['seconds'], phases[part]['status'])
    with patch.object(submitter, 'WORKER_RESTORE_PARTS', tuple(
            stage for stage in submitter.WORKER_RESTORE_PARTS if stage != part)):
        assert part not in restored_timings(), part
    assert restored_timings()[part] == expected, part
    print('GUARDED_SUBMITTER_RESTORE_TIMING', part, expected)
print('GUARDED_RESTORE_REPORT', len(frames), len(phases), 'labels projections')
PY
(cd scripts/search-measure && python3 -B - <<'PY'
import io
import unittest
from unittest.mock import patch
import stream_test

name = 'stream_test.CopyIntoPostgresTest.test_restore_counts_each_kind_against_its_own_source'
original = stream_test.RESTORED_SEARCH_ITEMS_SQL
for source, target, actual, expected in (
    ('FROM public.comments', 'FROM public.asks', "'comment': 5", "'comment': 3"),
    (' AND v.number = d.number', '', "'document': 8", "'document': 6"),
):
    faulty = original.replace(source, target, 1)
    assert original != faulty
    with patch.object(stream_test, 'RESTORED_SEARCH_ITEMS_SQL', faulty):
        report = io.StringIO()
        result = unittest.TextTestRunner(verbosity=2, stream=report).run(unittest.defaultTestLoader.loadTestsFromName(name))
        assert result.testsRun == len(result.failures) == 1 and not result.errors and not result.skipped, report.getvalue()
        assert actual in result.failures[0][1] and expected in result.failures[0][1], report.getvalue()
        print('NEGATIVE real PostgreSQL detects changed source count', actual, expected)

names = (name,
         'copy_run_job_test.KeywordHitsTest.test_a_copy_without_a_main_build_checks_its_first_builds_keyword_hits',
         'copy_run_job_test.KeywordHitsTest.test_an_ordinary_issue_only_copy_keeps_answers_without_keyword_evidence',
         'copy_run_test.MainBuildTest.test_issue_only_copy_publishes_answers_without_a_keyword_agreement_claim',
         'quality_run_test.RunnerTest.test_a_filter_value_the_route_would_refuse_is_refused_before_any_request',
         'copy_run_test.RefusalTest.test_estimate_creates_no_job',
         'copy_run_test.RefusalTest.test_estimate_and_run_print_the_same_rate_refusals_without_kubectl',
         'copy_run_test.RefusalTest.test_a_missing_quota_refuses_an_estimate_without_downloading_rates')
result = unittest.TextTestRunner(verbosity=2).run(unittest.defaultTestLoader.loadTestsFromNames(names))
assert result.testsRun == len(names) and not result.skipped and result.wasSuccessful(), result
PY
)
