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
import tracemalloc
import unittest
from unittest import mock


HERE = Path(__file__).resolve().parent
REPO = 'example/widgets'
INSTALLATION = 42
# A real installation ID has at least seven digits; the reader takes a smaller one for a test value. The stubbed
# refusal names no installation ID, so its print in a failing run of this test is no refusal in either reader.
REFUSAL = 'gh: API rate limit exceeded for installation. (HTTP 403)'
# theorem-labs/agent-infra job 163723139310 (main-failure-alert, 2026-12-31): a planted control dumps its fixture
# files under a header, and its fake gh answers the run read; theorem-labs/verified-software-internal job
# 163709079567: a pytest result line whose test ID holds GitHub's words. The Go scanner counts each read raw.
PLANTED = '\n'.join([
    '2026-12-31T02:17:26.0987396Z plant: fixture rate-message:',
    '2026-12-31T02:17:26.0995520Z   API rate limit exceeded',
    '2026-12-31T02:17:26.0998731Z plant: fixture rate-remaining:',
    '2026-12-31T02:17:26.1006407Z   0',
    '2026-12-31T02:17:26.4452074Z gh: API rate limit exceeded (HTTP 403)',
    '2026-12-31T02:17:26.6959434Z run 4242 could not be read: GitHub API rate limit exceeded, reset 2030-01-01T00:00:00Z',
    '2026-12-31T01:47:52.8951527Z unit-release-proof-graviton> PASSED full_stack_configurations/sel4_graviton/build/ci/'
    'tests/test_release_proof.py::test_github_answering_4xx_is_a_refused_receipt_not_an_unreachable_api'
    "[gh: API rate limit exceeded (HTTP 429)\\n-Refused-check the token's access]"])
# A REST body that names a test's installation, whose other lines the Go scanner drops only when it reads the line
# that names the installation, and a pytest result line whose test ID holds words only the Go scanner selects; then
# a real line.
SHAPES = '\n'.join([
    '2026-12-31T03:00:00.0000000Z ##[group]Run bash .github/scripts/read-runs.sh',
    '2026-12-31T03:00:00.0000001Z bash .github/scripts/read-runs.sh',
    '2026-12-31T03:00:00.0000002Z shell: /usr/bin/bash -e {0}',
    '2026-12-31T03:00:00.0000003Z ##[endgroup]',
    '2026-12-31T03:00:01.0000000Z {',
    '2026-12-31T03:00:01.0000001Z   "message": "API rate limit exceeded for installation ID 7.",',
    '2026-12-31T03:00:01.0000002Z   "documentation_url": '
    '"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",',
    '2026-12-31T03:00:01.0000003Z   "status": "403"',
    '2026-12-31T03:00:01.0000004Z }',
    "2026-12-31T03:00:02.0000000Z PASSED tests/test_read.py::test_ssh[Too Many Requests on ssh's stderr]",
    '2026-12-31T03:00:03.0000000Z ' + REFUSAL])
SCANNER_RUNFILE = os.environ.get('ACTIONS_TEST_SCANNER_RUNFILE')
SCANNER = str(Path(os.environ['TEST_SRCDIR'], SCANNER_RUNFILE)) if SCANNER_RUNFILE else 'event-jobs'
SCANNER_STUBS = ('broken', 'killed', 'garbled', 'incomplete', 'clean', 'record')


def raw_scan(text):
    """The lines at which the Go scanner, reading the text raw, starts its records."""
    raw = subprocess.run([SCANNER, 'scan-actions-log'], input=text.encode(), capture_output=True, check=True,
                         timeout=30)
    return [record['Line'] for record in json.loads(raw.stdout)['records']]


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
    if 'steps_read' in sql:
        # The event store's record of job 11: in 'missing' it ran no step; in 'missing-ran' it ran 48.
        if case == 'missing-unread':
            sys.exit(1)
        ran = case == 'missing-ran'
        if case in ('missing', 'missing-ran'):
            print(json.dumps(dict(job_id=11, repository='example/widgets', steps_read=1,
                runner_name='GitHub Actions 1000338018' if ran else '', steps=48 if ran else 0,
                started_at='2026-12-30 00:59:00.000',
                completed_at='2026-12-30 01:20:00.000' if ran else '2026-12-30 00:59:00.000')))
    elif 'FROM events.ci_jobs_public' in sql:
        assert sql.count("conclusion = 'failure'") == 2
        # In 'behind' the projection's first two reads end before the hour does and lack the hour's late job 12.
        # In 'silent' its first two reads hold no completed event at all, in the hour or after it.
        # In 'stuck' and 'stuck-refusal' it stays behind.
        with (root / 'projection-reads').open('a') as reads:
            reads.write('read\\n')
        behind = case.startswith('stuck') or (
            case in ('behind', 'silent') and len((root / 'projection-reads').read_text().splitlines()) <= 2)
        if case == 'silent' and behind:
            sys.exit(0)
        late = case == 'warm' or (case in ('behind', 'silent') and not behind)
        jobs = [11, 12] if late else [] if case in ('unaffected', 'check-only') else [11]
        print(json.dumps(dict(repository='example/widgets', settled=len(jobs) + 2,
            failed_jobs=[[91, job] for job in jobs], failure_times=[[job, 1000 + job] for job in jobs],
            latest_receipt=event if behind else end, projection_lag_seconds=1)))
    else:
        assert 'FROM events.github_deliveries_public AS deliveries' in sql
        if case == 'check-only':
            print(json.dumps(dict(repository='example/widgets', number=7, received_at=event,
                failed_checks=['CI'], check_apps=[['CI', 15368]], projection_lag_seconds=1,
                failing_checks=[dict(name='CI', url='https://github.com/example/widgets/actions/runs/91/job/13')])))
        elif case in ('quiet', 'stuck', 'stuck-refusal', 'pr-behind'):
            # A passing pull request in the hour and a receipt at its end leave no source unknown.
            # In 'pr-behind' the pull-request projection has no receipt at the hour's end.
            for number, received_at in ((8, event), (9, end))[:1 if case == 'pr-behind' else 2]:
                print(json.dumps(dict(repository='example/widgets', number=number, received_at=received_at,
                    failed_checks=[], check_apps=[], projection_lag_seconds=1, failing_checks=[])))
elif name == 'agent-secrets':
    assert args[:5] == ['TEST_PROFILE', '--target', 'example', '--wait', '0s']
    assert args[-3:] == ['--', 'printenv', 'TEST_PROFILE']
    record('broker')
    print(json.dumps(dict(installations=dict(example=dict(installation_id=42, token='ghs_fixture')))))
elif name == 'curl':
    assert args[:6] == ['-q', '--silent', '--show-error', '--proto', '=https', '--max-time']
    assert '--location' not in args and '-L' not in args and '--retry' not in args
    wire = sys.stdin.read()
    if args[-2:] == ['--config', '-']:
        assert '--header' not in args and 'ghs_fixture' not in wire
        signed = json.loads(wire.removeprefix('url = '))
        assert signed.startswith('https://fixture.actions.githubusercontent.com/log?job=')
        record('signed ' + signed.split('=')[-1])
        if '--output' in args:
            with (root / 'output-paths').open('a') as paths:
                paths.write(args[args.index('--output') + 1] + '\\n')
        if case == 'interrupted':
            os.kill(os.getppid(), signal.SIGKILL)
            sys.exit(0)
        if case == 'terminated':
            os.kill(os.getppid(), signal.SIGTERM)
        status, filler, long_line = '200', 0, 0
        if case == 'storage-failure':
            status, body = '503', ''
        elif case == 'marked':
            body = ('2026-12-30T00:59:50Z ##[group]Run cat "$RUNNER_TEMP/github-rate-refusals"\\n'
                    '2026-12-30T00:59:50Z shell: /usr/bin/bash\\n'
                    '2026-12-30T00:59:50Z ##[endgroup]\\n'
                    '2026-12-30T00:59:51Z github-rate-refusal class=primary credential=actions-job-token request=ABCD:1234:5432:ABCD answer=1\\n'
                    '2026-12-30T00:59:52Z gh: API rate limit exceeded (HTTP 403)\\n'
                    '2026-12-30T00:59:52Z run 4242 could not be read: GitHub API rate limit exceeded, reset 2030-01-01T00:00:00Z\\n'
                    '2026-12-30T00:59:53Z gh: Resource not accessible by integration (HTTP 403)')
        elif case in ('quiet', 'stuck'):
            body = '2026-12-30T00:59:51Z ##[error]Process completed with exit code 1.'
        elif case == 'section':
            body = ('2026-12-30T00:59:50Z ==================== Test output for //x:y_test (shard 1 of 2):\\n'
                    '2026-12-30T00:59:51Z gh: API rate limit exceeded (HTTP 403)\\n'
                    '2026-12-30T00:59:52Z ' + '=' * 80 + '\\n'
                    '2026-12-30T00:59:53Z ' + {refusal})
        elif case == 'large':
            # A real refusal after 17 MiB of other lines.
            filler, body = 17 * 1024 ** 2, '2026-12-30T00:59:51Z ' + {refusal}
        elif case == 'long-line':
            long_line, body = 16 * 1024 ** 2, ' API rate limit exceeded'
        elif case == 'planted':
            body = {planted}
        elif case == 'shapes':
            body = {shapes}
        elif case == 'dumped':
            # A fixture dump of an HTTP answer: shapes the Go reader takes for a refusal and this reader does not
            # select.
            body = ('2026-12-31T02:17:26Z plant: fixture rate-answer:\\n'
                    '2026-12-31T02:17:26Z   HTTP/2 403\\n'
                    '2026-12-31T02:17:26Z   x-ratelimit-remaining: 0\\n'
                    '2026-12-31T02:17:26Z   retry-after: 60\\n'
                    '2026-12-31T02:17:26Z   {{"message": "Forbidden", "status": "403"}}\\n'
                    '2026-12-31T02:17:26Z   API rate limit exceeded\\n'
                    '2026-12-31T02:17:27Z ' + {refusal})
        else:
            body = '2026-12-30T00:59:51Z ' + {refusal}
        body = body.encode()
        if '--max-filesize' in args and filler + long_line + len(body) > int(args[args.index('--max-filesize') + 1]):
            sys.stderr.write('curl: (63) Maximum file size exceeded\\n')
            sys.exit(63)
        write_out = args[args.index('--write-out') + 1].replace('%{{http_code}}', status)
        out = open(args[args.index('--output') + 1], 'wb') if '--output' in args else sys.stdout.buffer
        block = (b'2026-12-30T00:59:50Z ' + b'x' * 106 + b'\\n') * 8192
        for _ in range(filler // len(block)):
            out.write(block)
        out.write(b'x' * long_line + body)
        out.flush()
        if '--output' in args:
            out.close()
        sys.stdout.write(write_out)
    else:
        assert args[-3:-1] == ['--header', '@-']
        assert args[-1].startswith('https://api.github.com/repos/example/widgets/actions/jobs/')
        assert wire.startswith('Authorization: Bearer ghs_fixture\\n')
        job = args[-1].split('/')[-2]
        record('api ' + job)
        status = '403' if case == 'refused' else '404' if case.startswith('missing') else '302'
        location = 'https://fixture.actions.githubusercontent.com/log?job=' + job if status == '302' else ''
        body = 'API rate limit exceeded' if status == '403' else ''
        print('\\n'.join([body, status, 'core', '500', '15000', '14500', str(reset), '', location]))
elif name.endswith('-scanner'):
    assert args == ['scan-actions-log']
    record('scan')
    (root / 'scanned').write_bytes(sys.stdin.buffer.read())
    if name == 'killed-scanner':
        os.kill(os.getpid(), signal.SIGKILL)
    answers = {{'clean-scanner': '{{"records": [], "complete": true}}',
               'incomplete-scanner': '{{"records": [], "complete": false}}', 'garbled-scanner': '{{"records": [',
               'record-scanner': '{{"records": [{{"Class": "primary", "Credential": "actions-job-token", '
                                 '"Request": "", "Identity": "mark", "RefusedAt": "2026-12-30T00:59:51Z", "Line": 1}}], '
                                 '"complete": true}}'}}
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
        with sqlite3.connect(self.db) as db:
            db.execute('CREATE TABLE collector_requests (job_id INTEGER PRIMARY KEY, report_hour TEXT NOT NULL, '
                       'request_hour TEXT NOT NULL, repository TEXT NOT NULL, installation INTEGER NOT NULL, '
                       'outcome TEXT NOT NULL, rate_receipt TEXT)')
        self.trace = self.root / 'wire'
        stub = self.root / 'wire-stub'
        stub.write_text(WIRE.format(python=sys.executable, refusal=repr(REFUSAL), planted=repr(PLANTED),
                                    shapes=repr(SHAPES)))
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
        self.assertEqual([scan['records'][0]['Credential'] for scan in scans], ['installation', 'installation'])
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

    def test_missing_api_log_of_a_job_with_steps_or_an_unread_store_stays_unknown(self):
        for case, error in (('missing-ran', None), ('missing-unread', 'event-store query exited 1')):
            with self.subTest(case=case):
                self.fresh_state()
                report, calls = self.run_case(case, scanner=str(self.root / 'clean-scanner'))
                self.assertEqual(calls, ['api 11', 'broker'])
                self.assertEqual(report['unknown_by_reason'], {'GitHub API HTTP 404': 1})
                self.assertEqual((report['no_log_jobs'], report['repositories'][REPO]['no_log_jobs']), (0, []))
                self.assertEqual(report.get('no_log_check_error'), error)

    def test_a_job_that_ran_no_step_and_answers_api_404_has_no_log(self):
        report, calls = self.run_case('missing', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker'])
        self.assertEqual(report['unknown_by_reason'], {})
        self.assertEqual((report['failed_jobs_seen'], report['no_log_jobs'], report['jobs_with_log']), (1, 1, 0))
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 'UNKNOWN')
        self.assertEqual(report['repositories'][REPO]['no_log_jobs'], [dict(
            job_url='https://github.com/example/widgets/actions/runs/91/job/11', status='NO_LOG',
            reason='GitHub API HTTP 404', evidence=dict(
                repository='example/widgets', event_rows=1, runner_name='', steps=0, steps_read=1,
                started_at='2026-12-30 00:59:00.000', completed_at='2026-12-30 00:59:00.000'))])

    def test_each_no_log_condition_alone_keeps_the_job_unknown(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        fact = dict(repository='example/widgets', event_rows=1, runner_name='', steps=0, steps_read=1,
                    started_at='2026-12-30 00:59:00.000', completed_at='2026-12-30 00:59:00.000')
        self.assertTrue(collector.ran_no_step(fact, 'Example/Widgets'))
        for change in (dict(repository='example/other'), dict(runner_name='GitHub Actions 1000338018'),
                       dict(steps=48), dict(steps_read=0), dict(started_at=None, completed_at=None),
                       dict(completed_at='2026-12-30 01:20:00.000')):
            with self.subTest(change=change):
                self.assertFalse(collector.ran_no_step(fact | change, REPO))
        row = dict(job_id=11, repository='Example/Widgets', runner_name='', steps=0, steps_read=1,
                   started_at='2026-12-30 00:59:00.000', completed_at='2026-12-30 00:59:00.000')
        with mock.patch.object(collector.base, 'event_rows', lambda sql: [row, row]):
            self.assertEqual(collector.job_step_facts({11: REPO}), {11: fact | dict(event_rows=2)})
        # Completed rows of one job that disagree give no fact, so the job stays unknown.
        with mock.patch.object(collector.base, 'event_rows', lambda sql: [row, row | dict(steps=48)]):
            self.assertEqual(collector.job_step_facts({11: REPO}), {})

    def test_jobs_with_no_log_leave_the_coverage_alert_and_the_notice_count(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        healthy = dict(failed_jobs_seen=10, logs_read=8, refusals_found=0, no_log_jobs=2)
        self.assertFalse(collector.is_exception(healthy))
        self.assertTrue(collector.is_exception(healthy | dict(no_log_jobs=0)))
        self.assertTrue(collector.is_exception(healthy | dict(no_log_jobs=1)))
        sent = []

        def run(args, **options):
            sent.append(options.get('input'))
            return subprocess.CompletedProcess(args, 0, '{"payload": "sent"}', '')

        collector.write_json(self.slot / 'actions-report.json', dict(
            hour_end_utc=self.end.isoformat().replace('+00:00', 'Z'), phase='final', actions_job_tokens=dict(
                failed_jobs_seen=10, no_log_jobs=2, logs_read=7, identifiable_job_log_coverage_percent=87.5,
                charged_requests=8, observed_result='UNKNOWN', refusals_found=0, job_log_scan_refusals=0,
                job_log_scans_unavailable=0)))
        with mock.patch.object(subprocess, 'run', run):
            collector.notify_exception(self.slot, 'agent://recipient', 'gs://evidence/prefix')
        self.assertIn('Read 7 of 8 identifiable failed-job logs (87.5%). 2 failed jobs ran no step and have no log. ',
                      sent[-1])

    def test_installation_below_a_million_is_a_fixture_and_a_real_one_is_a_refusal(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        # theorem-labs/machcsl-linux-task job 163520312835, log line 2243: a unittest diff of a test's fake git error.
        diff = ("2026-12-30T19:48:24.8294500Z [0] +   'refs/tags/linux-grade-code/" + 'c' * 64 + "']] : "
                'git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 7.')

        def classify(lines):
            with mock.patch.object(collector, 'REAL_OWNERS', {'theorem-labs'}):
                return list(collector.classify_rate_limit_lines(lines, {REPO}))

        self.assertEqual(classify([diff]), [('fixture_rate_limit_lines', diff)])
        # The same fake error outside a diff: the installation ID alone decides, and a real owner does not override it.
        error = ('2026-12-30T19:48:24.8294500Z git ls-remote git@github.com:theorem-labs/machcsl-linux-task.git: '
                 'exit 128: remote: API rate limit exceeded for installation ID 7.')
        for small in ('1', '7', '77', '12345', '999999'):
            line = error.replace('installation ID 7.', f'installation ID {small}.')
            self.assertEqual(classify([line]), [('fixture_rate_limit_lines', line)])
        line = error.replace('installation ID 7.', 'installation ID 1000000.')
        self.assertEqual(classify([line]), [('refusals', line)])
        forms = (REFUSAL, 'remote: API rate limit exceeded for installation ID 170684165.',
                 'HTTP 403: API rate limit exceeded for installation_id=170684165',
                 '{"message": "API rate limit exceeded for installation ID 170684165.", "installation_id": 170684165}',
                 "git ls-remote: exit 128: remote: API rate limit exceeded for installation ID 170684165.")
        real = [f'2026-12-30T09:{index // 6:02d}:{index % 60:02d}.0000000Z {forms[index % len(forms)]}'
                for index in range(50)]
        self.assertEqual(classify(real), [('refusals', line) for line in real])

    def test_diff_go_test_and_unittest_lines_are_fixtures_before_any_real_evidence(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        # The Go reader drops these line shapes before it reads a line's credential, owner or repository.
        stamp = '2026-12-30T19:48:24.8294500Z '
        real = 'API rate limit exceeded for installation ID 170684165.'
        test = 'test_reads (test_release_tags.RefusalMarkTest.test_reads)'
        fixtures = [
            stamp + "[0] +   'git@github.com:theorem-labs/machcsl-linux-task.git']] : remote: " + real,
            stamp + '[0] -   remote: ' + real + ' repository=example/widgets',
            stamp + '- remote: ' + real,
            stamp + '##[error]+ remote: ' + real,
            stamp + '    scan_test.go:399: the line "remote: ' + real + '" counted',
            stamp + '\tscan_test.go:12: ' + real,
            # theorem-labs/machcsl-linux-task job 163520312835, lines 1212 and 1870, with GitHub's words in the label.
            stamp + f'[1]   {test} [API rate limit exceeded for theorem-labs] ... FAIL',
            stamp + f'[1] FAIL: {test} [API rate limit exceeded for theorem-labs]',
            stamp + f'ERROR: {test} [{real}]',
            stamp + f'{test} [{real}] ... ok',
            # Trailing blanks after the result, as the Go reader trims them.
            stamp + f'{test} [{real}] ... ok \t',
            stamp + f"{test} ... skipped 'API rate limit exceeded for installation ID 170684165'",
            # Any installation ID below 1,000,000 in any form makes the line a test's, as in the Go reader.
            stamp + 'installation_id=7 gh: API rate limit exceeded (HTTP 403) repository=theorem-labs/x',
            stamp + '{"installation_id": 7, "message": "API rate limit exceeded for installation ID 170684165."}',
            stamp + 'API rate limit exceeded for installation ID 170684165 and then installation ID 7.',
            # A pytest result line whose test ID holds the words: the summary form after a build's prefix (job
            # 163709079567), the verbose form with its progress, and a test in a class.
            PLANTED.splitlines()[-1],
            stamp + f'tests/test_read.py::test_reads[{real}] PASSED                                  [ 50%]',
            stamp + f'FAILED tests/test_read.py::ReadTest::test_reads[{real}]',
        ]
        refusals = [
            stamp + 'remote: ' + real,
            stamp + '  + remote: ' + real,
            stamp + '    scan.go:399: ' + real,
            stamp + 'scan_test.go:399: ' + real,
            stamp + f'{test} ... FAIL: {real}',
            stamp + f"{test} ... skipped 'flaky' {real}",
            stamp + 'API rate limit exceeded for user ID 7. repository=theorem-labs/machcsl-linux-task',
            stamp + 'installation_id=170684165 gh: API rate limit exceeded (HTTP 403) repository=theorem-labs/x',
            # A pytest summary line with an error message after the test ID counts, whatever brackets follow.
            stamp + f'FAILED tests/test_read.py::test_live - RuntimeError: {real}',
            stamp + f'FAILED tests/test_read.py::test_live[case] - RuntimeError: {real} [retry]',
            stamp + f'PASSED tests/test_read.py::test_live then {real}',
        ]
        with mock.patch.object(collector, 'REAL_OWNERS', {'theorem-labs'}):
            found = list(collector.classify_rate_limit_lines(fixtures + refusals, {REPO}))
        self.assertEqual(found, [('fixture_rate_limit_lines', line) for line in fixtures]
                         + [('refusals', line) for line in refusals])

    def test_bazel_test_output_lines_are_fixtures_and_real_lines_outside_stay_refusals(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        # theorem-labs/agent-infra job 163554146029: deploy_manual_writers_test's own output, a stubbed 403.
        stamp = '2026-12-30T20:40:56.01{:05d}Z '
        inside = [stamp.format(86364) + 'run 52463134306 could not be read: GitHub API rate limit exceeded, reset unknown',
                  stamp.format(88689) + 'gh: API rate limit exceeded (HTTP 403)']
        owner = stamp.format(88700) + 'GitHubError: GET repos/theorem-labs/agent-infra/x: gh: API rate limit exceeded for installation.'
        # A nine-digit installation inside the section is a refusal too: the section rule never hides real evidence.
        installation = stamp.format(88800) + 'gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)'
        after = ('2026-12-30T20:40:57.0000000Z HTTP 403: API rate limit exceeded for installation. If you reach out to '
                 'GitHub Support for help, please include the request ID 1E00:73149:235FC57:665417D:6B34D587')
        log = '\n'.join([
            stamp.format(82062) + 'INFO: From Testing //.github:deploy_manual_writers_test (shard 1 of 6):',
            stamp.format(82619) + '==================== Test output for //.github:deploy_manual_writers_test (shard 1 of 6):',
            *inside, owner, installation,
            stamp.format(99999) + '=' * 80,
            after])
        outcome = collector.log_outcome(log.splitlines())
        self.assertEqual(outcome, dict(matches=inside + [owner, installation, after],
                                       test_output=inside + [owner, installation]))
        self.assertEqual(collector.log_outcome([after]), dict(matches=[after]))
        with mock.patch.object(collector, 'REAL_OWNERS', {'theorem-labs'}):
            found = list(collector.classify_rate_limit_lines(outcome['matches'], {REPO}, outcome['test_output']))
            # With the section rule off, the same lines are refusals.
            unsectioned = [bucket for bucket, _ in collector.classify_rate_limit_lines(outcome['matches'], {REPO})]
        self.assertEqual(found, [('fixture_rate_limit_lines', inside[0]), ('fixture_rate_limit_lines', inside[1]),
                                 ('refusals', owner), ('refusals', installation), ('refusals', after)])
        self.assertEqual(unsectioned, ['refusals'] * 5)

    def test_a_test_output_line_is_a_fixture_and_the_scanner_reads_it_blanked(self):
        report, calls = self.run_case('section', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        cell = report['repositories'][REPO]
        fixture = '2026-12-30T00:59:51Z gh: API rate limit exceeded (HTTP 403)'
        refusal = '2026-12-30T00:59:53Z ' + REFUSAL
        self.assertEqual([entry['matched_line'] for entry in cell['fixture_rate_limit_lines']], [fixture])
        self.assertEqual([entry['matched_line'] for entry in cell['refusals']], [refusal])
        self.assertEqual((self.root / 'scanned').read_text().splitlines(),
                         ['2026-12-30T00:59:50Z ==================== Test output for //x:y_test (shard 1 of 2):', '',
                          '2026-12-30T00:59:52Z ' + '=' * 80, refusal])

    def test_every_line_of_a_fixture_dump_reaches_the_scanner_blanked(self):
        report, calls = self.run_case('dumped', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        cell = report['repositories'][REPO]
        refusal = '2026-12-31T02:17:27Z ' + REFUSAL
        self.assertEqual([entry['matched_line'] for entry in cell['fixture_rate_limit_lines']],
                         ['2026-12-31T02:17:26Z   API rate limit exceeded'])
        self.assertEqual([entry['matched_line'] for entry in cell['refusals']], [refusal])
        # The header and the line at the left margin after the dump reach the scanner as the log holds them.
        self.assertEqual((self.root / 'scanned').read_text().splitlines(),
                         ['2026-12-31T02:17:26Z plant: fixture rate-answer:', '', '', '', '', '', refusal])

    def test_a_fixture_a_script_dumps_under_its_header_is_no_refusal(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        planted = PLANTED.splitlines()[:4]
        stamp = '2026-12-31T02:17:27.{:07d}Z '
        # Controls: a line at the left margin after the dump, an indented line with no header before it, an indented
        # line after a header whose dump a line at the left margin ended, one after a line that holds a header's
        # words and more, and one after an indented header.
        after = stamp.format(1) + 'API rate limit exceeded for installation.'
        lone = [stamp.format(2) + 'plant: run 4242 created 2026-12-31T02:02:26Z',
                stamp.format(3) + '  API rate limit exceeded']
        ended = [stamp.format(4) + 'plant: fixture rate-message:', stamp.format(5) + 'echo done',
                 stamp.format(6) + '  API rate limit exceeded']
        longer = [stamp.format(7) + 'note: fixture file.json: extra', stamp.format(8) + '  API rate limit exceeded']
        indented = [stamp.format(9) + '  plant: fixture indented:', stamp.format(10) + '  API rate limit exceeded']
        outcome = collector.log_outcome(planted + [after] + lone + ended + longer + indented)
        self.assertEqual(outcome['fixture_dump'], [planted[1]])
        with mock.patch.object(collector, 'REAL_OWNERS', {'theorem-labs'}):
            found = list(collector.classify_rate_limit_lines(outcome['matches'], {REPO}, (), outcome['fixture_dump']))
        self.assertEqual(found, [('fixture_rate_limit_lines', planted[1]), ('refusals', after), ('refusals', lone[1]),
                                 ('refusals', ended[2]), ('refusals', longer[1]), ('refusals', indented[1])])

    def test_a_planted_fixture_block_and_a_pytest_result_line_give_no_go_record_through_the_collector(self):
        report, calls = self.run_case('planted')
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        cell = report['repositories'][REPO]
        self.assertEqual(cell['refusals'], [])
        self.assertEqual(len(cell['fixture_rate_limit_lines']), 4)
        self.assertEqual([(scan['scan_complete'], scan['records']) for scan in cell['job_log_scans']], [(True, [])])
        # Control: read raw, the planted block gives the Go scanner records for the dumped line and the fake gh
        # line, and the pytest line read alone gives one; the collector blanks every fixture line before the scanner
        # reads it. Read after the block, the pytest line starts no record of its own, so it is read alone here.
        planted = PLANTED.splitlines()
        block = raw_scan('\n'.join(planted[:-1]))
        self.assertIn(2, block)
        self.assertIn(5, block)
        self.assertEqual(raw_scan(planted[-1]), [1])

    def test_the_scanner_gets_a_test_installation_body_whole_and_a_pytest_line_blanked(self):
        report, calls = self.run_case('shapes', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        cell = report['repositories'][REPO]
        lines = SHAPES.splitlines()
        self.assertEqual([entry['matched_line'] for entry in cell['refusals']], [lines[-1]])
        self.assertIn(lines[5], [entry['matched_line'] for entry in cell['fixture_rate_limit_lines']])
        # The line that names the installation reaches the scanner, which drops it with the rest of its body; the
        # pytest line reaches it blank.
        self.assertEqual((self.root / 'scanned').read_text().splitlines(), lines[:9] + ['', lines[-1]])

    def test_a_test_installation_body_and_a_pytest_line_give_no_go_record_through_the_collector(self):
        report, calls = self.run_case('shapes')
        cell = report['repositories'][REPO]
        self.assertEqual([[record['Line'] for record in scan['records']] for scan in cell['job_log_scans']], [[11]])
        # Controls: read alone, the pytest line gives the Go scanner a record, and the body gives one with the line
        # that names the installation blanked; read whole, the body gives none.
        lines = SHAPES.splitlines()
        self.assertTrue(raw_scan(lines[9]))
        self.assertTrue(raw_scan('\n'.join(lines[:5] + [''] + lines[6:9])))
        self.assertEqual(raw_scan('\n'.join(lines[:9])), [])

    def test_a_refusal_after_17_mib_of_a_signed_log_is_found_without_a_size_cap(self):
        report, calls = self.run_case('large', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {})
        refusal = '2026-12-30T00:59:51Z ' + REFUSAL
        self.assertEqual([entry['matched_line'] for entry in report['repositories'][REPO]['refusals']], [refusal])
        self.assertEqual(report['job_log_scans_unavailable'], 0)
        self.assertEqual((self.root / 'scanned').stat().st_size, 17 * 1024 ** 2 + len(refusal))

    def test_a_signed_log_line_over_16_mib_is_unknown(self):
        report, calls = self.run_case('long-line', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {'signed job log has a line over 16 MiB': 1})

    def test_a_signed_log_is_read_a_line_at_a_time_up_to_16_mib_and_an_empty_one_is_unknown(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_inputs as inputs
        log = self.root / 'log'
        for body in (b'', b'\n', b' \r\n\t\n'):
            log.write_bytes(body)
            with self.assertRaisesRegex(RuntimeError, '^signed job log is empty$'):
                list(inputs.signed_log_lines(log))
        # A line of exactly 16 MiB is whole, ended by LF, by CRLF or by the log's end; one byte more is not.
        limit = 16 * 1024 ** 2
        for body, lengths in ((b'x' * limit + b'\nlast\n', [5, limit, 4]), (b'x' * limit + b'\r\nlast\n', [5, limit, 4]),
                              (b'x' * limit, [5, limit])):
            log.write_bytes(b'first\r\n' + body)
            self.assertEqual([len(line) for line in inputs.signed_log_lines(log)], lengths)
            log.write_bytes(b'first\n' + body.replace(b'x' * limit, b'x' * (limit + 1)))
            with self.assertRaisesRegex(RuntimeError, '^signed job log has a line over 16 MiB$'):
                list(inputs.signed_log_lines(log))
        # An 8 MiB log of short lines is never held whole.
        log.write_bytes((b'2026-12-30T00:59:50Z ' + b'x' * 106 + b'\n') * (8 * 8192))
        tracemalloc.start()
        try:
            lines = sum(1 for _ in inputs.signed_log_lines(log))
            peak = tracemalloc.get_traced_memory()[1]
        finally:
            tracemalloc.stop()
        self.assertEqual(lines, 8 * 8192)
        self.assertLess(peak, 2 ** 20)

    def test_the_scanner_gets_one_more_second_per_mib_of_log(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        timeouts = []

        def download(location, path):
            path.write_bytes((b'2026-12-30T00:59:50Z ' + b'x' * 1002 + b'\n') * (17 * 1024))

        def scan(args, **options):
            timeouts.append(options['timeout'])
            return subprocess.CompletedProcess(args, 0, b'{"records": [], "complete": true}', b'')

        with mock.patch.object(collector, 'ROOT', self.root), mock.patch.object(collector, 'SCANNER', 'scanner'), \
                mock.patch.object(collector.base, 'download_signed_actions_log', download), \
                mock.patch.object(subprocess, 'run', scan):
            outcome = collector.read_signed_outcome('https://fixture.actions.githubusercontent.com/log', {REPO})
        self.assertEqual((outcome['dispatch_scan_complete'], timeouts), (True, [15 + 17]))
        self.assertEqual(list(self.root.glob('scratch/*')), [])

    def test_a_final_pass_behind_the_workflow_projection_is_read_again_until_it_catches_up(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        behind = 'workflow_job_completions has no receipt through the hour end'
        path = self.slot / 'actions-report.json'
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        with mock.patch.dict(os.environ, self.environment('behind')), mock.patch.object(sys, 'argv', argv), \
                contextlib.redirect_stdout(io.StringIO()):
            # A once run reads the hour one time and does not wait.
            collector.main()
            first = json.loads(path.read_text())['actions_job_tokens']
            self.assertIn(behind, first['unknown_reasons'])
            self.assertEqual(first['projection_wait_until_utc'],
                             (self.end + dt.timedelta(hours=6)).isoformat().replace('+00:00', 'Z'))
            # A report from before this change has no wait end, so a restart does not read its hour again.
            report = json.loads(path.read_text())
            until = report['actions_job_tokens'].pop('projection_wait_until_utc')
            collector.write_json(path, report)
            reads, _ = self.watch_hour(collector)
            self.assertEqual(reads, 0)
            report['actions_job_tokens']['projection_wait_until_utc'] = until
            collector.write_json(path, report)
            # The restart reads the hour again until the projection passes the hour end.
            reads, _ = self.watch_hour(collector)
        caught_up = json.loads(path.read_text())['actions_job_tokens']
        self.assertEqual(reads, 2)
        self.assertNotIn(behind, caught_up['unknown_reasons'])
        self.assertNotIn('projection_wait_until_utc', caught_up)
        self.assertEqual(sorted(entry['job_url'][-2:] for entry in caught_up['repositories'][REPO]['refusals']),
                         ['11', '12'])
        # Each job's log is requested once in the hour: the reads again request only the late job 12.
        self.assertEqual(sorted(self.trace.read_text().splitlines()),
                         ['api 11', 'api 12', 'broker', 'broker', 'scan', 'scan', 'signed 11', 'signed 12'])

    def test_a_workflow_projection_with_no_event_of_the_hour_is_read_again(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        path = self.slot / 'actions-report.json'
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        with mock.patch.dict(os.environ, self.environment('silent')), mock.patch.object(sys, 'argv', argv), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            first = json.loads(path.read_text())['actions_job_tokens']
            self.assertIn('no completed workflow-job events verified in this hour', first['unknown_reasons'])
            self.assertEqual(first['projection_wait_until_utc'],
                             (self.end + dt.timedelta(hours=6)).isoformat().replace('+00:00', 'Z'))
            reads, _ = self.watch_hour(collector)
        caught_up = json.loads(path.read_text())['actions_job_tokens']
        self.assertEqual(reads, 2)
        self.assertNotIn('projection_wait_until_utc', caught_up)
        self.assertEqual(sorted(entry['job_url'][-2:] for entry in caught_up['repositories'][REPO]['refusals']),
                         ['11', '12'])
        self.assertEqual(sorted(self.trace.read_text().splitlines()),
                         ['api 11', 'api 12', 'broker', 'scan', 'scan', 'signed 11', 'signed 12'])

    def test_a_pull_request_projection_behind_the_hour_end_alone_is_not_waited_for(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        path = self.slot / 'actions-report.json'
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        with mock.patch.dict(os.environ, self.environment('pr-behind')), mock.patch.object(sys, 'argv', argv), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            first = json.loads(path.read_text())['actions_job_tokens']
            reads, _ = self.watch_hour(collector)
        self.assertEqual(first['unknown_reasons'], ['pr_check_settlements has no receipt through the hour end'])
        self.assertNotIn('projection_wait_until_utc', first)
        self.assertEqual(reads, 0)

    def stay_behind(self, case):
        """Read the hour once, then in watch mode, while the workflow-job projection stays behind it."""
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        # Hourly reads again keep the test short; the watch test checks the ten-minute cadence.
        recheck = dt.timedelta(hours=1)
        with mock.patch.dict(os.environ, self.environment(case)), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'PROJECTION_RECHECK', recheck), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            reads, clock = self.watch_hour(collector)
        report = json.loads((self.slot / 'actions-report.json').read_text())['actions_job_tokens']
        self.assertEqual(report['unknown_reasons'], ['workflow_job_completions has no receipt through the hour end'])
        wait_end = self.end + dt.timedelta(hours=6)
        self.assertLessEqual(clock, wait_end)
        self.assertGreater(clock + recheck, wait_end)
        # The hour ended one to two hours ago, so four or five hourly reads fit before the wait ends.
        self.assertGreaterEqual(reads, 4)
        # The reads again find no new job, so they request no log and no credential.
        self.assertEqual(sorted(self.trace.read_text().splitlines()), ['api 11', 'broker', 'scan', 'signed 11'])
        return report

    def test_a_projection_that_stays_behind_ends_its_wait_six_hours_after_the_hour(self):
        report = self.stay_behind('stuck')
        self.assertEqual((report['refusals_found'], report['observed_result']), (0, 'UNKNOWN'))

    def test_a_refusal_read_while_the_projection_stays_behind_is_observed(self):
        report = self.stay_behind('stuck-refusal')
        self.assertEqual((report['refusals_found'], report['observed_result']), (1, 'OBSERVED'))

    def test_watch_notifies_after_the_first_final_pass_and_reads_again_every_ten_minutes(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector

        class Stop(BaseException):
            pass

        clock, sleeps, notices = [self.end + dt.timedelta(minutes=10)], [], []
        hour_run = collector.run_hour

        def sleep(seconds):
            sleeps.append(seconds)
            clock[0] += dt.timedelta(seconds=seconds)

        def run_hour(end, **options):
            if end != self.end:
                raise Stop
            return hour_run(end, **options)

        def notify(slot, recipient, prefix):
            if slot == self.slot:
                notices.append(clock[0])

        argv = ['actions_refusal_collector.py', 'watch',
                *self.arguments(scanner=str(self.root / 'clean-scanner'))[1:],
                '--recipient', 'agent://recipient', '--evidence-prefix', 'gs://evidence/prefix']
        # A two-hour wait keeps the test short; the six-hour end is checked by the stay-behind tests.
        with mock.patch.dict(os.environ, self.environment('stuck-refusal')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'PROJECTION_WAIT', dt.timedelta(hours=2)), \
                mock.patch.object(collector, 'clock_utc', lambda: clock[0]), \
                mock.patch.object(collector, 'time', mock.Mock(sleep=sleep)), \
                mock.patch.object(collector, 'run_hour', run_hour), \
                mock.patch.object(collector, 'notify_exception', notify), \
                contextlib.redirect_stdout(io.StringIO()), self.assertRaises(Stop):
            collector.main()
        # The first final pass's notice goes out at once; the wait for the projection does not hold it back.
        self.assertEqual(notices[0], self.end + collector.PROJECTION_ALLOWANCE)
        # After the initial pass and the first final pass, a ten-minute sleep comes before each read again.
        rereads = len((self.root / 'projection-reads').read_text().splitlines()) - 2
        self.assertGreaterEqual(rereads, 5)
        self.assertEqual(sleeps[2:2 + rereads], [600] * rereads)
        report = json.loads((self.slot / 'actions-report.json').read_text())['actions_job_tokens']
        self.assertEqual((report['refusals_found'], report['observed_result']), (1, 'OBSERVED'))

    def test_a_deferred_hour_delivers_each_waiting_pass_and_a_failed_delivery_does_not_stop_it(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        delivered, failures = [], [sqlite3.OperationalError('database is locked')]

        def run_hour(end, on_wait=None, **options):
            self.assertEqual(end, self.end)
            # Two passes wait for the projection: the first one's delivery fails, the second one's goes out.
            on_wait(self.slot)
            on_wait(self.slot)
            return self.slot

        def finish_slot(slot, recipient, prefix):
            delivered.append((slot, recipient, prefix))
            if failures:
                raise failures.pop()
            return True

        with mock.patch.object(collector, 'ROOT', self.root):
            collector.initialize()
            with contextlib.closing(collector.ledger()) as db, db:
                db.execute('INSERT INTO deferred_reports (report_hour, capture_id) VALUES (?, ?)',
                           (collector.base.iso(self.end), 'capture'))
            with mock.patch.object(collector, 'run_hour', run_hour), \
                    mock.patch.object(collector, 'finish_slot', finish_slot), \
                    contextlib.redirect_stdout(io.StringIO()) as out:
                collector.resume_deferred(self.end + dt.timedelta(hours=1), 'agent://recipient', 'gs://evidence/prefix')
        # Each waiting pass is delivered, and the hour's final pass after the wait.
        self.assertEqual(delivered, [(self.slot, 'agent://recipient', 'gs://evidence/prefix')] * 3)
        self.assertIn('Actions report delivery pending (OperationalError): database is locked', out.getvalue())

    def watch_hour(self, collector):
        """Run the watch command's pass of the hour on a clock that each sleep moves forward."""
        clock = [dt.datetime.now(dt.timezone.utc)]
        reads = self.root / 'projection-reads'
        before = len(reads.read_text().splitlines())

        def sleep(seconds):
            clock[0] += dt.timedelta(seconds=seconds)

        with mock.patch.object(collector, 'clock_utc', lambda: clock[0]), \
                mock.patch.object(collector, 'time', mock.Mock(sleep=sleep)):
            collector.run_hour(self.end)
        return len(reads.read_text().splitlines()) - before, clock[0]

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

    def test_a_killed_read_leaves_its_download_in_scratch_and_the_next_run_removes_it(self):
        clean = str(self.root / 'clean-scanner')
        self.assertEqual(self.invoke('interrupted', scanner=clean).returncode, -9)
        download = Path((self.root / 'output-paths').read_text().split()[0])
        self.assertEqual(download.parent.parent, self.root / 'scratch')
        self.assertTrue(download.parent.exists())
        self.run_case('interrupted', scanner=clean)
        self.assertEqual(list(self.root.glob('scratch/*')), [])

    def test_a_terminated_run_exits_and_removes_its_download(self):
        result = self.invoke('terminated', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(result.returncode, 143, result.stderr)
        download = Path((self.root / 'output-paths').read_text().split()[0])
        self.assertEqual(download.parent.parent, self.root / 'scratch')
        self.assertFalse(download.parent.exists())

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
