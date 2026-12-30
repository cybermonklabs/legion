import datetime as dt
import fcntl
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest


HERE = Path(__file__).resolve().parent
REPO = 'example/widgets'
INSTALLATION = 42
REFUSAL = 'gh: API rate limit exceeded for installation ID 77. (HTTP 403)'
SCANNER_RUNFILE = os.environ.get('ACTIONS_TEST_SCANNER_RUNFILE')
SCANNER = str(Path(os.environ['TEST_SRCDIR'], SCANNER_RUNFILE)) if SCANNER_RUNFILE else 'event-jobs'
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
        assert sql.count("conclusion = 'failure'") == 2
        jobs = [11, 12] if case == 'warm' else [] if case in ('unaffected', 'check-only') else [11]
        print(json.dumps(dict(repository='example/widgets', settled=len(jobs) + 2,
            failed_jobs=[[91, job] for job in jobs], failure_times=[[job, 1000 + job] for job in jobs],
            latest_receipt=end, projection_lag_seconds=1)))
    else:
        assert 'FROM events.github_deliveries_public AS deliveries' in sql
        if case == 'check-only':
            print(json.dumps(dict(repository='example/widgets', number=7, received_at=event,
                failed_checks=['CI'], check_apps=[['CI', 15368]], projection_lag_seconds=1,
                failing_checks=[dict(name='CI', url='https://github.com/example/widgets/actions/runs/91/job/13')])))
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
elif name == 'broken-scanner':
    assert args == ['scan-actions-log']
    record('scan')
    sys.exit(3)
else:
    raise AssertionError(name)
'''


class CollectorTest(unittest.TestCase):
    def setUp(self):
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
        with sqlite3.connect(self.db) as db:
            db.execute('CREATE TABLE collector_requests (job_id INTEGER PRIMARY KEY, report_hour TEXT NOT NULL, '
                       'request_hour TEXT NOT NULL, repository TEXT NOT NULL, installation INTEGER NOT NULL, '
                       'outcome TEXT NOT NULL, rate_receipt TEXT)')
        self.trace = self.root / 'wire'
        stub = self.root / 'wire-stub'
        stub.write_text(WIRE.format(python=sys.executable, refusal=repr(REFUSAL)))
        stub.chmod(0o700)
        for cmd in ('agent-secrets', 'curl', 'tq', 'broken-scanner'):
            (self.root / cmd).symlink_to(stub)

    def invoke(self, case, scanner=SCANNER, cap='300', paced=('paced-fixture', '43'), end=None):
        return subprocess.run([sys.executable, '-B', str(HERE / 'actions_refusal_collector.py'), 'once',
                               (end or self.end).isoformat(), '--state-dir', str(self.root),
                               '--broker-profile', 'TEST_PROFILE', '--scanner', scanner, '--hourly-request-cap', cap,
                               '--paced-owner', paced[0], '--paced-installation', paced[1]],
                              env=os.environ | {'PATH': f'{self.root}:{os.environ["PATH"]}',
                                                'ACTIONS_TEST_ROOT': str(self.root), 'ACTIONS_TEST_CASE': case},
                              capture_output=True, text=True, timeout=30)

    def run_case(self, case, **options):
        result = self.invoke(case, **options)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        report = json.loads((self.slot / 'report.json').read_text())['actions_job_tokens']
        calls = sorted(self.trace.read_text().splitlines()) if self.trace.exists() else []
        return report, calls

    def test_passing_timed_out_and_unaffected_jobs_make_no_log_request(self):
        report, calls = self.run_case('unaffected')
        self.assertEqual(calls, [])
        self.assertEqual(report['repositories'][REPO]['settled_jobs_seen'], 2)
        self.assertEqual(report['repositories'][REPO]['job_log_scans'], [])
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 'UNKNOWN')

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

    def test_unavailable_scan_is_an_exception(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        quiet = dict(failed_jobs_seen=1, logs_read=1, refusals_found=0, job_log_scans_unavailable=0)
        self.assertFalse(collector.is_exception(quiet))
        self.assertTrue(collector.is_exception(quiet | dict(job_log_scans_unavailable=1)))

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


if __name__ == '__main__':
    unittest.main()
