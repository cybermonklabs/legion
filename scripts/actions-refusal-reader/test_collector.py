import contextlib
import datetime as dt
import fcntl
import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock


HERE = Path(__file__).resolve().parent
REPO = 'example/widgets'
INSTALLATION = 42
REFUSAL = 'gh: API rate limit exceeded for installation ID 77. (HTTP 403)'
# A failed job's log whose only 403 is a permission answer that names "Too Many Requests": in the
# body gh printed after its line, and in a gh line of its own. The reader counts none of them.
PERMISSION_LOG = ''.join(f'2026-12-30T00:59:5{second}Z {line}\n' for second, line in (
    (0, '##[group]Run bash .github/scripts/read-runs.sh'), (0, '##[endgroup]'), (1, 'HTTP/2 403'),
    (1, 'gh: Resource not accessible by integration (HTTP 403)'),
    (1, '{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest",'
        '"note":"Too Many Requests"}'),
    (2, 'gh: Resource not accessible by integration. Too Many Requests (HTTP 403)')))
# A passing job's log with two refusals gh-read.sh marked, neither with a request ID, and its count
# step's copies of both marks.
MARK = 'github-rate-refusal class=secondary credential=actions-job-token answer={} words=gh: Forbidden (HTTP 403)'
MARKS_LOG = ''.join(f'2026-12-30T00:59:5{second}Z {line}\n' for second, line in (
    (0, '##[group]Run bash .github/scripts/read-runs.sh'), (0, '##[endgroup]'),
    (1, MARK.format(1)), (1, 'gh: Forbidden (HTTP 403)'), (2, MARK.format(2)), (2, 'gh: Forbidden (HTTP 403)'),
    (3, '##[group]Run marks=$RUNNER_TEMP/github-rate-refusals state=whole count=0'), (3, '##[endgroup]'),
    (3, MARK.format(1)), (3, MARK.format(2))))
RATE_LOG = '2026-12-30T00:59:51Z gh: API rate limit exceeded for installation ID 4242424242. (HTTP 403)\n'
SCANNER_RUNFILE = os.environ.get('ACTIONS_TEST_SCANNER_RUNFILE')
SCANNER = str(Path(os.environ['TEST_SRCDIR'], SCANNER_RUNFILE)) if SCANNER_RUNFILE else 'event-jobs'
SCANNER_STUBS = ('broken', 'killed', 'garbled', 'incomplete', 'clean', 'record', 'two-record')
WIRE = '''#!{python}
import json
import os
from pathlib import Path
import signal
import sys

root = Path(os.environ['ACTIONS_TEST_ROOT'])
case = os.environ['ACTIONS_TEST_CASE']
end, event, reset = json.loads((root / 'times.json').read_text())
name, *args = sys.argv
name = Path(name).name

def record(line):
    with (root / 'wire').open('a') as w:
        w.write(line + '\\n')

if name == 'tq':
    assert args[:3] == ['--format', 'JSONEachRow', 'sql']
    sql = args[-1]
    if 'FROM events.ci_jobs_public' in sql:
        assert sql.count("conclusion = 'failure'") == 3
        jobs = [11, 12] if case == 'warm' else [] if case in ('unaffected', 'check-only') else [11]
        receipts, unread = [], 0
        if case.startswith('receipt-'):
            jobs, receipts, unread = json.loads((root / 'receipt-events.json').read_text())
        receipt_fields = dict(job_receipts=receipts, steps_unread_jobs=unread) if 'AS job_receipts' in sql else {{}}
        print(json.dumps(dict(repository='example/widgets', settled=len(jobs) + 2,
            failed_jobs=[[91, job] for job in jobs], failure_times=[[job, 1000 + job] for job in jobs],
            latest_receipt=end, projection_lag_seconds=1, **receipt_fields)))
    else:
        assert 'FROM events.github_deliveries_public AS deliveries' in sql
        if case == 'check-only':
            print(json.dumps(dict(repository='example/widgets', number=7, received_at=event,
                failed_checks=['CI'], check_apps=[['CI', 15368]], projection_lag_seconds=1,
                failing_checks=[dict(name='CI', url='https://github.com/example/widgets/actions/runs/91/job/13')])))
        elif case == 'quiet' or case.startswith('receipt-'):
            # A passing pull request in the hour and a receipt at its end leave no source unknown.
            for number, received_at in ((8, event), (9, end)):
                print(json.dumps(dict(repository='example/widgets', number=number, received_at=received_at,
                    failed_checks=[], check_apps=[], projection_lag_seconds=1, failing_checks=[])))
elif name == 'agent-secrets':
    assert args[:5] == ['TEST_PROFILE', '--target', 'example', '--wait', '0s']
    assert args[-3:] == ['--', 'printenv', 'TEST_PROFILE']
    record('broker')
    print(json.dumps(dict(installations=dict(example=dict(installation_id=42, token='ghs_fixture')))))
elif name == 'curl':
    assert args[:8] == ['-q', '--silent', '--show-error', '--proto', '=https', '--max-time', '15', '--max-filesize']
    assert '--location' not in args and '-L' not in args and '--retry' not in args
    wire = sys.stdin.read()
    if args[-2:] == ['--config', '-']:
        assert '--header' not in args and 'ghs_fixture' not in wire
        signed = json.loads(wire.removeprefix('url = '))
        assert signed.startswith('https://fixture.actions.githubusercontent.com/log?job=')
        record('signed ' + signed.split('=')[-1])
        if case == 'interrupted':
            os.kill(os.getppid(), signal.SIGKILL)
            sys.exit(0)
        if case == 'storage-failure':
            sys.stdout.write('\\n503')
        elif case == 'marked':
            sys.stdout.write('2026-12-30T00:59:50Z ##[group]Run cat "$RUNNER_TEMP/github-rate-refusals"\\n'
                             '2026-12-30T00:59:50Z shell: /usr/bin/bash\\n'
                             '2026-12-30T00:59:50Z ##[endgroup]\\n'
                             '2026-12-30T00:59:51Z github-rate-refusal class=primary credential=actions-job-token request=ABCD:1234:5432:ABCD answer=1\\n'
                             '2026-12-30T00:59:52Z gh: API rate limit exceeded (HTTP 403)\\n'
                             '2026-12-30T00:59:52Z run 4242 could not be read: GitHub API rate limit exceeded, reset 2030-01-01T00:00:00Z\\n'
                             '2026-12-30T00:59:53Z gh: Resource not accessible by integration (HTTP 403)\\n200')
        elif case == 'quiet':
            sys.stdout.write('2026-12-30T00:59:51Z ##[error]Process completed with exit code 1.\\n200')
        elif case == 'receipt-permission' or case == 'receipt-mixed' and signed.endswith('=11'):
            sys.stdout.write({permission_log} + '200')
        elif case == 'receipt-mixed':
            sys.stdout.write({marks_log} + '200')
        elif case == 'receipt-rate':
            sys.stdout.write({rate_log} + '200')
        elif case.startswith('receipt-'):
            sys.stdout.write('2026-12-30T00:59:51Z completed job\\n200')
        else:
            sys.stdout.write('2026-12-30T00:59:51Z ' + {refusal} + '\\n200')
    else:
        assert args[-3:-1] == ['--header', '@-']
        assert args[-1].startswith('https://api.github.com/repos/example/widgets/actions/jobs/')
        assert wire.startswith('Authorization: Bearer ghs_fixture\\n')
        job = args[-1].split('/')[-2]
        record('api ' + job)
        status = '403' if case == 'refused' else '404' if case == 'missing' else '302'
        location = 'https://fixture.actions.githubusercontent.com/log?job=' + job if status == '302' else ''
        body = 'API rate limit exceeded' if status == '403' else ''
        print('\\n'.join([body, status, 'core', '500', '15000', '14500', str(reset), '', location]))
elif name.endswith('-scanner'):
    assert args == ['scan-actions-log']
    record('scan')
    sys.stdin.read()
    if name == 'killed-scanner':
        os.kill(os.getpid(), signal.SIGKILL)
    answers = {{'clean-scanner': '{{"records": [], "complete": true}}',
               'incomplete-scanner': '{{"records": [], "complete": false}}', 'garbled-scanner': '{{"records": ['}}
    record_data = {{"Class": "primary", "Credential": "actions-job-token",
                   "Request": "", "Identity": "mark", "RefusedAt": "2026-12-30T00:59:51Z", "Line": 1}}
    if name in ('record-scanner', 'two-record-scanner'):
        records = [record_data]
        if name == 'two-record-scanner':
            records.append(dict(record_data, Identity='other-mark', Line=2))
        print(json.dumps(dict(records=records, complete=True)))
        sys.exit(0)
    if name not in answers:
        sys.exit(3)
    print(answers[name])
else:
    raise AssertionError(name)
'''


class CollectorTest(unittest.TestCase):
    def setUp(self):
        self.fresh_state()

    def fresh_state(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.end = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(hours=1)).replace(minute=0, second=0, microsecond=0)
        self.slot = self.root / 'hourly' / self.end.strftime('%Y%m%dT%H%MZ')
        self.slot.mkdir(parents=True)
        (self.slot / 'report.json').write_text(json.dumps({'hour_end_utc': self.end.isoformat().replace('+00:00', 'Z')}))
        (self.root / 'times.json').write_text(json.dumps([
            self.end.isoformat(), (self.end - dt.timedelta(seconds=5)).isoformat(),
            int((dt.datetime.now(dt.timezone.utc) + dt.timedelta(hours=1)).timestamp()),
        ]))
        self.lock = self.root / 'actions-collector.lock'
        self.lock.touch()
        self.db = self.root / 'actions-log-requests.sqlite3'
        with contextlib.closing(sqlite3.connect(self.db)) as db, db:
            db.execute('CREATE TABLE collector_requests (job_id INTEGER PRIMARY KEY, report_hour TEXT NOT NULL, '
                       'request_hour TEXT NOT NULL, repository TEXT NOT NULL, installation INTEGER NOT NULL, '
                       'outcome TEXT NOT NULL, rate_receipt TEXT)')
        self.trace = self.root / 'wire'
        stub = self.root / 'wire-stub'
        stub.write_text(WIRE.format(python=sys.executable, refusal=repr(REFUSAL), permission_log=repr(PERMISSION_LOG),
                                    marks_log=repr(MARKS_LOG), rate_log=repr(RATE_LOG)))
        stub.chmod(0o700)
        for cmd in ('agent-secrets', 'curl', 'tq', *(f'{name}-scanner' for name in SCANNER_STUBS)):
            (self.root / cmd).symlink_to(stub)

    def arguments(self, scanner=SCANNER, cap='300', paced=('paced-fixture', '43'), end=None, owners=()):
        return ['once', (end or self.end).isoformat(), '--state-dir', str(self.root),
                '--broker-profile', 'TEST_PROFILE', '--scanner', scanner, '--hourly-request-cap', cap,
                '--paced-owner', paced[0], '--paced-installation', paced[1],
                *(flag for owner in owners for flag in ('--observed-owner', owner))]

    def environment(self, case):
        return {'PATH': f'{self.root}:{os.environ["PATH"]}', 'ACTIONS_TEST_ROOT': str(self.root),
                'ACTIONS_TEST_CASE': case}

    def invoke(self, case, **options):
        return subprocess.run([sys.executable, '-B', str(HERE / 'actions_refusal_collector.py'),
                               *self.arguments(**options)],
                              env=os.environ | self.environment(case), capture_output=True, text=True, timeout=30)

    def run_case(self, case, **options):
        result = self.invoke(case, **options)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.printed = [json.loads(line) for line in result.stdout.splitlines() if line.startswith('{')]
        report = json.loads((self.slot / 'report.json').read_text())['actions_job_tokens']
        calls = sorted(self.trace.read_text().splitlines()) if self.trace.exists() else []
        return report, calls

    def test_passing_timed_out_and_unaffected_jobs_make_no_log_request(self):
        report, calls = self.run_case('unaffected')
        self.assertEqual(calls, [])
        self.assertEqual(report['repositories'][REPO]['settled_jobs_seen'], 2)
        self.assertEqual(report['repositories'][REPO]['job_log_scans'], [])
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 'UNKNOWN')

    def receipt_events(self, *receipts, failed=(), unread=0):
        (self.root / 'receipt-events.json').write_text(json.dumps([failed, receipts, unread]))

    def assert_receipt_counts(self, report, failed, marked, unread, read, records, unavailable):
        expected = dict(failed_jobs_seen=failed, marked_jobs_seen=marked, steps_unread_jobs=unread,
                        logs_read=read, job_log_scan_refusals=records, job_log_scans_unavailable=unavailable)
        for result in (report, report['repositories'][REPO]):
            self.assertEqual({name: result.get(name) for name in expected}, expected)

    def test_passing_receipt_with_two_records_reads_once(self):
        name = 'github-rate-refusals 2 whole'
        self.receipt_events([91, 12, 1012, [name]])
        report, calls = self.run_case('receipt-two', scanner='two-record-scanner')
        self.assertEqual(calls, ['api 12', 'broker', 'scan', 'signed 12'])
        self.assert_receipt_counts(report, 0, 1, 0, 1, 2, 0)
        self.assertEqual(report['observed_result'], 'OBSERVED')
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 100.0)
        scan, = report['repositories'][REPO]['job_log_scans']
        self.assertTrue(scan['scan_complete'])
        self.assertEqual(scan['receipt'], [name])

    def test_zero_whole_receipt_suppresses_log_read(self):
        self.receipt_events([91, 12, 1012, ['github-rate-refusals 0 whole']])
        report, calls = self.run_case('receipt-zero', scanner='clean-scanner')
        self.assertEqual(calls, [])
        self.assert_receipt_counts(report, 0, 0, 0, 0, 0, 0)
        self.assertEqual(report['observed_result'], 'NO_OBSERVED')

    def test_permission_only_log_read_through_a_lost_receipt_counts_zero(self):
        # The real reader reads the log; its twin below, a rate refusal on the same path, is counted.
        for case, records, refusal_lines, observed in (('receipt-permission', 0, 0, 'UNKNOWN'),
                                                       ('receipt-rate', 1, 1, 'OBSERVED')):
            with self.subTest(case=case):
                self.fresh_state()
                self.receipt_events([91, 12, 1012, ['github-rate-refusals 0 lost']])
                report, calls = self.run_case(case)
                self.assertEqual(calls, ['api 12', 'broker', 'signed 12'])
                self.assert_receipt_counts(report, 0, 1, 0, 1, records, 1)
                self.assertEqual((report['refusals_found'], report['observed_result']), (refusal_lines, observed))
                scan, = report['repositories'][REPO]['job_log_scans']
                self.assertEqual((len(scan['records']), scan['scan_complete']), (records, False))

    def test_failed_permission_log_and_passing_marks_are_read_once_each(self):
        # A failed job whose only 403 is a permission answer naming "Too Many Requests", and a
        # passing job whose receipt counts two marked refusals with no request ID, read by the real
        # reader in one pass: one log request and one download each, and complete coverage.
        name = 'github-rate-refusals 2 whole'
        self.receipt_events([91, 12, 1012, [name]], failed=[11])
        report, calls = self.run_case('receipt-mixed')
        self.assertEqual(calls, ['api 11', 'api 12', 'broker', 'signed 11', 'signed 12'])
        self.assert_receipt_counts(report, 1, 1, 0, 2, 2, 0)
        self.assertEqual((report['refusals_found'], report['observed_result']), (0, 'OBSERVED'))
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 100.0)
        scans = {scan['job_id']: scan for scan in report['repositories'][REPO]['job_log_scans']}
        self.assertEqual((scans[11]['records'], scans[11]['scan_complete'], scans[11].get('receipt')), ([], True, None))
        self.assertEqual([(record['Class'], record['Credential'], record['Request'], record['Identity'])
                          for record in scans[12]['records']],
                         [('secondary', 'actions-job-token', '', 'mark')] * 2)
        self.assertEqual((scans[12]['scan_complete'], scans[12]['receipt']), (True, [name]))

    def test_lost_unknown_and_malformed_receipts_make_clean_scans_unavailable(self):
        for receipt in ('0 lost', 'unknown', 'count missing'):
            with self.subTest(receipt=receipt):
                self.fresh_state()
                name = f'github-rate-refusals {receipt}'
                self.receipt_events([91, 12, 1012, [name]])
                report, calls = self.run_case('receipt-incomplete', scanner='clean-scanner')
                self.assertEqual(calls, ['api 12', 'broker', 'scan', 'signed 12'])
                self.assert_receipt_counts(report, 0, 1, 0, 1, 0, 1)
                self.assertEqual(report['observed_result'], 'UNKNOWN')
                scan, = report['repositories'][REPO]['job_log_scans']
                self.assertEqual(scan['receipt'], [name])
                self.assertFalse(scan['scan_complete'])
                self.assertIn(name, scan['reason'])

    def test_failed_job_with_receipt_is_read_once(self):
        name = 'github-rate-refusals 1 whole'
        self.receipt_events([91, 11, 1011, [name]], failed=[11])
        report, calls = self.run_case('receipt-failed', scanner='record-scanner')
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        self.assert_receipt_counts(report, 1, 0, 0, 1, 1, 0)
        scan, = report['repositories'][REPO]['job_log_scans']
        self.assertEqual(scan.get('receipt'), [name])
        self.assertTrue(scan['scan_complete'])
        self.assertEqual(report['observed_result'], 'OBSERVED')

    def test_receipt_shortfall_names_both_counts_and_marks_the_scan_unavailable(self):
        self.receipt_events([91, 11, 1011, ['github-rate-refusals 2 whole']], failed=[11])
        report, calls = self.run_case('receipt-short', scanner='record-scanner')
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        scan, = report['repositories'][REPO]['job_log_scans']
        self.assertFalse(scan['scan_complete'])
        self.assertRegex(scan['reason'], r'\b2\b.*\b1\b')
        self.assert_receipt_counts(report, 1, 0, 0, 1, 1, 1)
        self.assertEqual(report['observed_result'], 'OBSERVED')

    def test_repeated_job_deliveries_keep_all_receipt_names(self):
        names = ['github-rate-refusals 0 whole', 'github-rate-refusals 2 whole']
        self.receipt_events([91, 12, 1012, [names[0]]], [91, 12, 1012, [names[1]]], [91, 12, 1012, [names[1]]])
        report, calls = self.run_case('receipt-repeated', scanner='two-record-scanner')
        self.assertEqual(calls, ['api 12', 'broker', 'scan', 'signed 12'])
        self.assert_receipt_counts(report, 0, 1, 0, 1, 2, 0)
        scan, = report['repositories'][REPO]['job_log_scans']
        self.assertEqual(scan['receipt'], names)

    def test_unread_steps_leave_hour_unknown_without_a_log_request(self):
        self.receipt_events(unread=2)
        report, calls = self.run_case('receipt-steps-unread', scanner='clean-scanner')
        self.assertEqual(calls, [])
        self.assertEqual(report['observed_result'], 'UNKNOWN')
        self.assert_receipt_counts(report, 0, 0, 2, 0, 0, 0)
        self.assertTrue(any('2 non-failed jobs' in reason and 'steps' in reason for reason in report['unknown_reasons']))

    def test_bad_workflow_receipt_fields_leave_the_source_unknown(self):
        for receipts, unread in (([[91, 12, 1012, [3]]], 0), ([[91, 12, 'bad', ['github-rate-refusals unknown']]], 0),
                                 ([[91, 12]], 0), ([], -1), ([], True)):
            with self.subTest(receipts=receipts, unread=unread):
                self.fresh_state()
                self.receipt_events(*receipts, unread=unread)
                report, calls = self.run_case('receipt-invalid', scanner='clean-scanner')
                self.assertEqual(calls, [])
                self.assertEqual(report['observed_result'], 'UNKNOWN')
                self.assertIn('workflow_job_completions read failed (ValueError)', report['unknown_reasons'])

    def test_failed_and_marked_jobs_share_paced_cap_and_resume_from_ledger(self):
        import actions_refusal_collector as collector

        name = 'github-rate-refusals 2 whole'
        self.receipt_events([91, 10, 1010, [name]], failed=[11])
        now = self.end + dt.timedelta(hours=2, minutes=5)
        times = json.loads((self.root / 'times.json').read_text())
        times[2] = int((now + dt.timedelta(hours=2)).timestamp())
        (self.root / 'times.json').write_text(json.dumps(times))
        args = self.arguments(scanner='two-record-scanner', cap='1', paced=('example', '42'))
        with mock.patch.dict(os.environ, self.environment('receipt-cap')), \
                mock.patch.object(sys, 'argv', ['actions_refusal_collector.py', *args]), \
                mock.patch.object(collector, 'clock_utc', return_value=now), contextlib.redirect_stdout(io.StringIO()):
            collector.main()
        path = self.slot / 'report.json'
        report = json.loads(path.read_text())['actions_job_tokens']
        self.assertEqual(sorted(self.trace.read_text().splitlines()), ['api 11', 'broker', 'scan', 'signed 11'])
        self.assertEqual((report['charged_requests'], report['deferred_job_logs'], report['unknown_by_reason']),
                         (1, 1, {'installation 42 reached the 1-request UTC hourly cap': 1}))
        self.assert_receipt_counts(report, 1, 1, 0, 1, 2, 0)
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 50.0)

        later = self.end + dt.timedelta(hours=1)
        args = self.arguments(scanner='two-record-scanner', cap='1', paced=('example', '42'), end=later)
        args[0] = 'watch'
        (self.root / 'receipt-events.json').unlink()
        with mock.patch.dict(os.environ, self.environment('receipt-cap')), \
                mock.patch.object(sys, 'argv', ['actions_refusal_collector.py', *args]), \
                mock.patch.object(collector, 'clock_utc', return_value=now + dt.timedelta(hours=1)), \
                mock.patch.object(collector, 'run_hour', side_effect=StopIteration) as next_hour, \
                contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaises(StopIteration):
                collector.main()
        next_hour.assert_called_once_with(later, refresh=False)
        report = json.loads(path.read_text())['actions_job_tokens']
        self.assertEqual(sorted(self.trace.read_text().splitlines()),
                         ['api 10', 'api 11', 'broker', 'broker', 'scan', 'scan', 'signed 10', 'signed 11'])
        self.assertEqual((report['charged_requests'], report['deferred_job_logs'], report['observed_result']),
                         (2, 0, 'OBSERVED'))
        self.assert_receipt_counts(report, 1, 1, 0, 2, 4, 0)
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 100.0)
        scans = report['repositories'][REPO]['job_log_scans']
        self.assertEqual([(scan['job_id'], scan['receipt']) for scan in scans], [(11, None), (10, [name])])

    def test_paced_installation_stops_at_the_operator_hourly_cap(self):
        # The collector holds every paced request in the last 20 seconds of a UTC hour.
        left = 3600 - (time.time() % 3600)
        if left < 30:
            time.sleep(left + 1)
        report, calls = self.run_case('warm', cap='1', paced=('example', '42'))
        self.assertEqual(calls, ['api 12', 'broker', 'signed 12'])
        self.assertEqual(report['budget_policy']['max_requests_per_utc_hour'], 1)
        self.assertEqual(report['deferred_job_logs'], 1)
        self.assertEqual(report['unknown_by_reason'], {'installation 42 reached the 1-request UTC hourly cap': 1})

    def test_paced_owner_answered_with_another_installation_sends_no_request(self):
        report, calls = self.run_case('warm', paced=('example', '43'))
        self.assertEqual(calls, ['broker'])
        self.assertEqual(report['deferred_job_logs'], 2)
        self.assertEqual(report['unknown_by_reason'], {'broker returned an unexpected installation for example': 2})

    def test_reused_unscanned_log_counts_only_in_its_original_hour(self):
        scanner = str(self.root / 'broken-scanner')
        earlier = self.end - dt.timedelta(hours=1)
        earlier_utc = earlier.isoformat().replace('+00:00', 'Z')
        slot = self.root / 'hourly' / earlier.strftime('%Y%m%dT%H%MZ')
        slot.mkdir()
        (slot / 'report.json').write_text(json.dumps({'hour_end_utc': earlier_utc}))
        first = self.invoke('scan-failure', scanner=scanner, end=earlier)
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout)
        original = json.loads((slot / 'report.json').read_text())['actions_job_tokens']
        self.assertEqual(original['job_log_scans_unavailable'], 1)
        report, calls = self.run_case('scan-failure', scanner=scanner)
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        self.assertEqual(report['repositories'][REPO]['job_log_scans'][0]['report_hour_utc'], earlier_utc)
        self.assertEqual(report['job_log_scans_unavailable'], 0)

    def test_reused_scanned_refusal_counts_only_in_its_original_hour(self):
        scanner = str(self.root / 'record-scanner')
        earlier = self.end - dt.timedelta(hours=1)
        slot = self.root / 'hourly' / earlier.strftime('%Y%m%dT%H%MZ')
        slot.mkdir()
        (slot / 'report.json').write_text(json.dumps({'hour_end_utc': earlier.isoformat().replace('+00:00', 'Z')}))
        first = self.invoke('quiet', scanner=scanner, end=earlier)
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout)
        original = json.loads((slot / 'report.json').read_text())['actions_job_tokens']
        self.assertEqual((original['job_log_scan_refusals'], original['observed_result']), (1, 'OBSERVED'))
        report, calls = self.run_case('quiet', scanner=scanner)
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        self.assertEqual((report['job_log_scan_refusals'], report['observed_result']), (0, 'NO_OBSERVED'))

    def test_absent_scanner_refuses_before_broker(self):
        result = self.invoke('warm', scanner=str(self.root / 'no-such-scanner'))
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn('is not an executable', result.stderr)
        self.assertFalse(self.trace.exists())

    def test_failed_scan_counts_unavailable_and_replays_without_download(self):
        scanner = str(self.root / 'broken-scanner')
        report, calls = self.run_case('scan-failure', scanner=scanner)
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        scan = report['repositories'][REPO]['job_log_scans'][0]
        self.assertIsNone(scan['records'])
        self.assertEqual(scan['reason'], 'structured scan failed (CalledProcessError)')
        self.assertEqual(report['logs_read'], 1)
        self.assertEqual(report['job_log_scans_unavailable'], 1)
        repeated, replay_calls = self.run_case('scan-failure', scanner=scanner)
        self.assertEqual(replay_calls, calls)
        self.assertEqual(repeated['job_log_scans_unavailable'], 1)

    def test_unscanned_log_leaves_the_hour_unknown_and_names_the_count(self):
        # The clean scanner is the control: a complete scan of the same log leaves the hour NO_OBSERVED.
        for name, observed, unavailable in (('clean', 'NO_OBSERVED', 0), ('broken', 'UNKNOWN', 1),
                                            ('killed', 'UNKNOWN', 1), ('garbled', 'UNKNOWN', 1),
                                            ('incomplete', 'UNKNOWN', 1)):
            with self.subTest(scanner=name):
                self.fresh_state()
                report, calls = self.run_case('quiet', scanner=str(self.root / f'{name}-scanner'))
                self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
                cell = report['repositories'][REPO]
                self.assertEqual((cell['observed_result'], cell['job_log_scans_unavailable']), (observed, unavailable))
                self.assertEqual((report['observed_result'], report['job_log_scans_unavailable']),
                                 (observed, unavailable))
                self.assertEqual([(line['observed'], line['scans_unavailable']) for line in self.printed],
                                 [(observed, unavailable)])

    def test_scanner_timeout_leaves_the_hour_unknown(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        send = subprocess.run

        def run(args, *rest, **options):
            if args[1:] == ['scan-actions-log']:
                raise subprocess.TimeoutExpired(args, options['timeout'])
            return send(args, *rest, **options)

        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        with mock.patch.dict(os.environ, self.environment('quiet')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(subprocess, 'run', run), contextlib.redirect_stdout(io.StringIO()):
            collector.main()
        report = json.loads((self.slot / 'report.json').read_text())['actions_job_tokens']
        self.assertEqual(report['repositories'][REPO]['job_log_scans'][0]['reason'],
                         'structured scan failed (TimeoutExpired)')
        self.assertEqual((report['observed_result'], report['job_log_scans_unavailable']), ('UNKNOWN', 1))

    def test_unavailable_scan_or_scanned_refusal_is_an_exception(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        quiet = dict(failed_jobs_seen=1, logs_read=1, refusals_found=0, job_log_scans_unavailable=0,
                     job_log_scan_refusals=0)
        self.assertFalse(collector.is_exception(quiet))
        self.assertTrue(collector.is_exception(quiet | dict(job_log_scans_unavailable=1)))
        self.assertTrue(collector.is_exception(quiet | dict(job_log_scan_refusals=1)))

    def test_a_rise_in_any_exception_count_sends_a_new_notice(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        sent = []

        def run(args, **options):
            sent.append((args, options.get('input')))
            return subprocess.CompletedProcess(args, 0, '{"payload": "sent"}', '')

        def notify(**counts):
            result = dict(failed_jobs_seen=2, logs_read=1, identifiable_job_log_coverage_percent=50.0,
                          charged_requests=1, observed_result='UNKNOWN', refusals_found=0, job_log_scan_refusals=0,
                          job_log_scans_unavailable=0)
            collector.write_json(self.slot / 'actions-report.json', dict(
                hour_end_utc=self.end.isoformat().replace('+00:00', 'Z'), phase='final',
                actions_job_tokens=result | counts))
            before = len(sent)
            with mock.patch.object(subprocess, 'run', run):
                collector.notify_exception(self.slot, 'agent://recipient', 'gs://evidence/prefix')
            return [args[0] for args, _ in sent[before:]]

        notice = ['gcloud', 'envoy']
        self.assertEqual(notify(), notice)
        self.assertEqual(notify(), [])
        self.assertEqual(notify(job_log_scans_unavailable=1), notice)
        self.assertIn('UNKNOWN. ', sent[-1][1])
        self.assertIn(' 1 job-log scans unavailable. ', sent[-1][1])
        self.assertEqual(notify(job_log_scan_refusals=1), notice)
        self.assertIn(' 1 structured refusal records. ', sent[-1][1])
        self.assertEqual(notify(job_log_scan_refusals=1, job_log_scans_unavailable=1), [])
        uploads = [args[-1] for args, _ in sent if args[0] == 'gcloud']
        self.assertEqual(len(set(uploads)), len(uploads), uploads)
        # The running collector's notice names only its refusal lines.
        (self.slot / 'actions-notified.json').write_text(json.dumps(dict(refusals_found=0)))
        self.assertEqual(notify(job_log_scans_unavailable=1), notice)

    def test_failed_check_without_failed_job_projection_is_selected(self):
        report, calls = self.run_case('check-only')
        self.assertEqual(calls, ['api 13', 'broker', 'signed 13'])
        self.assertEqual(report['repositories'][REPO]['job_log_scans'][0]['job_id'], 13)

    def test_warm_owner_downloads_two_logs_and_replays_saved_records(self):
        report, calls = self.run_case('warm')
        self.assertEqual(calls, ['api 11', 'api 12', 'broker', 'signed 11', 'signed 12'])
        scans = report['repositories'][REPO]['job_log_scans']
        self.assertEqual([scan['job_id'] for scan in scans], [12, 11])
        self.assertEqual([scan['scan_complete'] for scan in scans], [True, True])
        self.assertEqual([scan['records'][0]['Class'] for scan in scans], ['primary', 'primary'])
        self.assertEqual([scan['records'][0]['Credential'] for scan in scans], ['installation:77', 'installation:77'])
        repeated, replay_calls = self.run_case('warm')
        self.assertEqual(replay_calls, calls)
        self.assertEqual(repeated['repositories'][REPO]['job_log_scans'], scans)

    def test_refused_api_log_never_calls_signed_storage(self):
        report, calls = self.run_case('refused')
        self.assertEqual(calls, ['api 11', 'broker'])
        self.assertIsNone(report['repositories'][REPO]['job_log_scans'][0]['records'])
        self.assertEqual(report['repositories'][REPO]['job_log_scans'][0]['reason'],
                         'GitHub refused the collector with HTTP 403 rate-limit wording or headers')

    def test_marked_record_reaches_census_with_fixture_and_permission_prints_excluded(self):
        report, calls = self.run_case('marked')
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        cell = report['repositories'][REPO]
        self.assertEqual(len(cell['fixture_rate_limit_lines']), 2)
        scan = cell['job_log_scans'][0]
        self.assertTrue(scan['scan_complete'])
        self.assertEqual([(record['Class'], record['Credential'], record['Request']) for record in scan['records']],
                         [('primary', 'actions-job-token', 'ABCD:1234:5432:ABCD')])
        self.assertEqual((cell['refusals_found'], cell['job_log_scan_refusals'], cell['observed_result']),
                         (0, 1, 'OBSERVED'))
        self.assertEqual((report['refusals_found'], report['job_log_scan_refusals'], report['observed_result']),
                         (0, 1, 'OBSERVED'))

    def test_missing_api_log_never_calls_signed_storage(self):
        report, calls = self.run_case('missing')
        self.assertEqual(calls, ['api 11', 'broker'])
        self.assertEqual(report['unknown_by_reason'], {'GitHub API HTTP 404': 1})

    def test_storage_failure_does_not_retry(self):
        report, calls = self.run_case('storage-failure')
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {'signed job log HTTP 503': 1})
        _, repeated = self.run_case('storage-failure')
        self.assertEqual(repeated, calls)

    def test_same_lock_blocks_overlap_and_restart_does_not_refetch_interrupted_signed_get(self):
        with self.lock.open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            overlap = self.invoke('interrupted')
            self.assertIn('BlockingIOError', overlap.stderr)
            self.assertFalse(self.trace.exists())
        interrupted = self.invoke('interrupted')
        self.assertEqual(interrupted.returncode, -9)
        calls = sorted(self.trace.read_text().splitlines())
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        report, repeated = self.run_case('interrupted')
        self.assertEqual(repeated, calls)
        self.assertEqual(report['unknown_by_reason'], {'request began but recorded no log outcome': 1})

    def test_empty_state_directory_cannot_contact_broker(self):
        self.db.unlink()
        result = self.invoke('warm')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('unable to open database file', result.stderr)
        self.assertFalse(self.trace.exists())

    def test_blank_observed_owner_refuses_before_broker(self):
        clean = str(self.root / 'clean-scanner')
        for owner in ('', ' '):
            with self.subTest(owner=owner):
                result = self.invoke('warm', scanner=clean, owners=('example', owner))
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn('--observed-owner must name an owner', result.stderr)
                self.assertFalse(self.trace.exists())
        accepted = self.invoke('warm', scanner=clean, owners=('example',))
        self.assertEqual(accepted.returncode, 0, accepted.stderr)


if __name__ == '__main__':
    unittest.main()
