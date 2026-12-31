import contextlib
import datetime as dt
import fcntl
import io
import json
import os
from pathlib import Path
import shutil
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
# A REST body that names a test's installation, which the Go scanner judges when the body ends and drops whole, since
# it names a test's installation and no real one; a pytest result line whose test ID holds words only the Go scanner
# selects; then a real line.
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
# Two 403s whose message is a permission phrase and whose errors name a limit, each in a step of its own: GraphQL's
# RATE_LIMITED, which both readers select, and "Too Many Requests", which only the Go scanner selects.
MIXED = '\n'.join([
    '2026-12-31T03:00:00.0000000Z ##[group]Run bash .github/scripts/read-issues.sh',
    '2026-12-31T03:00:00.0000001Z bash .github/scripts/read-issues.sh',
    '2026-12-31T03:00:00.0000002Z shell: /usr/bin/bash -e {0}',
    '2026-12-31T03:00:00.0000003Z ##[endgroup]',
    '2026-12-31T03:00:01.0000000Z HTTP/2 403',
    '2026-12-31T03:00:01.0000001Z {"message":"Resource not accessible by integration",'
    '"errors":[{"type":"RATE_LIMITED","message":"Something went wrong."}]}',
    '2026-12-31T03:00:02.0000000Z ##[group]Run bash .github/scripts/read-pulls.sh',
    '2026-12-31T03:00:02.0000001Z bash .github/scripts/read-pulls.sh',
    '2026-12-31T03:00:02.0000002Z shell: /usr/bin/bash -e {0}',
    '2026-12-31T03:00:02.0000003Z ##[endgroup]',
    '2026-12-31T03:00:03.0000000Z HTTP/2 403',
    '2026-12-31T03:00:03.0000001Z {"message":"Resource not accessible by integration",'
    '"errors":[{"message":"Too Many Requests"}]}'])
# One stamped line inside a fixture dump and after it, and another inside a Bazel test-output section and after it.
# Each line outside is a refusal, though its text is the text of a fixture line.
REPEATED = '\n'.join([
    '2026-12-31T02:17:26.0995520Z plant: fixture rate-message:',
    '2026-12-31T02:17:26.0995520Z   API rate limit exceeded',
    '2026-12-31T02:17:26.0995520Z echo done',
    '2026-12-31T02:17:26.0995520Z   API rate limit exceeded',
    '2026-12-31T02:17:26.0995520Z ==================== Test output for //x:y_test (shard 1 of 2):',
    '2026-12-31T02:17:26.0995520Z gh: API rate limit exceeded (HTTP 403)',
    '2026-12-31T02:17:26.0995520Z ' + '=' * 80,
    '2026-12-31T02:17:26.0995520Z gh: API rate limit exceeded (HTTP 403)'])
# "installation 2 of 3" counts installations and names none: a refusal that says it, and a fixture line (a test's
# owner, acme) that says it, which the Go scanner would count if the collector left it.
COUNTED = '\n'.join([
    '2026-12-31T04:00:00.0000000Z installation 2 of 3: gh: API rate limit exceeded (HTTP 403)',
    '2026-12-31T04:00:01.0000000Z gh: API rate limit exceeded for acme/widgets, installation 2 of 3'])
# A refusal line longer than the Go scanner's 64 KiB line buffer.
WIDE = '2026-12-30T00:59:51Z ' + REFUSAL + ' ' + 'x' * 64 * 1024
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
        with (root / 'step-queries').open('a') as queries:
            queries.write('read\\n')
        asked = '11, 12' if case == 'missing-two' else '11'
        assert "SELECT job_id, repository, runner_name, length(steps) AS steps, steps_read, steps_present," in sql
        assert "WHERE job_id IN (" + asked + ") AND action = 'completed' AND status = 'completed'" in sql
        # The event store's record of job 11: in 'missing', 'missing-two' and 'signed-missing' its delivery held an
        # empty step array; in 'missing-omitted' the delivery omitted the array (steps_present 0) and in
        # 'missing-legacy' the row predates that column (null), each with no step and no runner; in 'missing-ran' it ran
        # 48; in 'missing-other' only job 12, which was not asked for, ran none; in 'missing-none' the store holds no
        # row; in 'missing-null' its answer is no row at all. In 'missing-two' job 12 ran 48 steps.
        if case == 'missing-unread':
            sys.exit(1)
        if case == 'missing-null':
            print('null')
        ran = case == 'missing-ran'
        present = 0 if case == 'missing-omitted' else None if case == 'missing-legacy' else 1
        if case in ('missing', 'missing-ran', 'missing-other', 'signed-missing', 'missing-two', 'missing-omitted',
                    'missing-legacy'):
            print(json.dumps(dict(job_id=12 if case == 'missing-other' else 11, repository='example/widgets',
                steps_read=1, steps_present=present, runner_name='GitHub Actions 1000338018' if ran else '',
                steps=48 if ran else 0, started_at='2026-12-30 00:59:00.000',
                completed_at='2026-12-30 01:20:00.000' if ran else '2026-12-30 00:59:00.000')))
        if case == 'missing-two':
            print(json.dumps(dict(job_id=12, repository='example/widgets', steps_read=1, steps_present=1,
                runner_name='GitHub Actions 1000338019', steps=48, started_at='2026-12-30 00:58:00.000',
                completed_at='2026-12-30 01:20:00.000')))
    elif 'FROM events.ci_jobs_public' in sql:
        assert sql.count("conclusion = 'failure'") == 2
        # In 'behind' the projection's first two reads end before the hour does and lack the hour's late job 12.
        # In 'silent' its first two reads hold no completed event at all, in the hour or after it.
        # In 'stuck' and 'stuck-refusal' it stays behind; in 'stuck-late' it stays behind and holds the late job 12
        # from its second read on.
        # In 'late-receipt' its one receipt after the hour end is that of a job of the hour, 61 minutes after the hour
        # end, so the hour after the hour end holds no receipt.
        # In 'named-quiet' its first read also holds example/quiet, with no failed job, and each later read fails.
        with (root / 'projection-reads').open('a') as reads:
            reads.write('read\\n')
        count = len((root / 'projection-reads').read_text().splitlines())
        if case == 'named-quiet' and count > 1:
            sys.exit(1)
        behind = case.startswith('stuck') or case in ('late-receipt', 'named-quiet') or (
            case in ('behind', 'silent') and count <= 2)
        if case == 'silent' and behind:
            sys.exit(0)
        late = (case in ('warm', 'terminated-after-scan', 'missing-two') or (case in ('behind', 'silent') and not behind)
                or (case == 'stuck-late' and count > 1))
        jobs = [11, 12] if late else [] if case in ('unaffected', 'check-only', 'none-failed') else [11]
        latest = event if behind else end
        # A projection that reached the hour end holds a receipt at the start of the hour after the asked hour's end.
        hour_end = sql.split("received_at >= parseDateTimeBestEffort('")[1].split("'")[0]
        if case == 'late-receipt':
            import datetime
            latest = (datetime.datetime.fromisoformat(end) + datetime.timedelta(minutes=61)).isoformat()
        print(json.dumps(dict(repository='example/widgets', settled=len(jobs) + 2,
            failed_jobs=[[91, job] for job in jobs], failure_times=[[job, 1000 + job] for job in jobs],
            latest_receipt=latest, receipt_after_hour_end=None if behind else hour_end, projection_lag_seconds=1)))
        if case == 'named-quiet':
            print(json.dumps(dict(repository='example/quiet', settled=2, failed_jobs=[], failure_times=[],
                latest_receipt=event, receipt_after_hour_end=None, projection_lag_seconds=1)))
    else:
        assert 'FROM events.github_deliveries_public AS deliveries' in sql
        if case == 'check-only':
            print(json.dumps(dict(repository='example/widgets', number=7, received_at=event,
                failed_checks=['CI'], check_apps=[['CI', 15368]], projection_lag_seconds=1,
                failing_checks=[dict(name='CI', url='https://github.com/example/widgets/actions/runs/91/job/13')])))
        elif case in ('quiet', 'none-failed', 'stuck', 'stuck-refusal', 'pr-behind'):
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
        if case == 'terminated-twice':
            import fcntl
            import time
            os.kill(os.getppid(), signal.SIGTERM)
            time.sleep(0.5)
            os.kill(os.getppid(), signal.SIGTERM)
            time.sleep(1)
            with (root / 'actions-collector.lock').open('r+') as lock:
                try:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    held = 'free'
                except BlockingIOError:
                    held = 'held'
            (root / 'lock-after-stop').write_text(held)
        status, filler, long_line, line = '200', 0, 0, b'2026-12-30T00:59:50Z ' + b'x' * 106 + b'\\n'
        if case in ('storage-failure', 'signed-missing'):
            status, body = '503' if case == 'storage-failure' else '404', ''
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
        elif case == 'named-quiet':
            # A refusal line that names only example/quiet, a repository with no failed job in the hour.
            body = '2026-12-30T00:59:51Z gh: API rate limit exceeded for repo=example/quiet (HTTP 403)'
        elif case == 'section':
            body = ('2026-12-30T00:59:50Z ==================== Test output for //x:y_test (shard 1 of 2):\\n'
                    '2026-12-30T00:59:51Z gh: API rate limit exceeded (HTTP 403)\\n'
                    '2026-12-30T00:59:52Z ' + '=' * 80 + '\\n'
                    '2026-12-30T00:59:53Z ' + {refusal})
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
        elif case in {bodies}:
            body = {bodies}[case]
        elif case == 'large':
            # A real refusal after 17 MiB of other lines.
            filler, body = 17 * 1024 ** 2, '2026-12-30T00:59:51Z ' + {refusal}
        elif case == 'long-line':
            long_line, body = 16 * 1024 ** 2, ' API rate limit exceeded'
        elif case == 'all-matching':
            # 17 MiB of rate-limit lines, more than a read keeps.
            filler, body = 17 * 1024 ** 2, ''
            line = b'2026-12-30T00:59:50Z gh: API rate limit exceeded (HTTP 403) ' + b'x' * 67 + b'\\n'
        else:
            body = '2026-12-30T00:59:51Z ' + {refusal}
        body = body.encode()
        if '--max-filesize' in args and filler + long_line + len(body) > int(args[args.index('--max-filesize') + 1]):
            sys.stderr.write('curl: (63) Maximum file size exceeded\\n')
            sys.exit(63)
        write_out = args[args.index('--write-out') + 1].replace('%{{http_code}}', status)
        out = open(args[args.index('--output') + 1], 'wb') if '--output' in args else sys.stdout.buffer
        block = line * 8192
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
        if case == 'terminated-after-scan' and job == '11':
            # The stop request comes while this log request runs, after job 12's download and scan finished.
            import time
            for _ in range(400):
                if (root / 'scanned').exists() and not list((root / 'scratch').glob('actions-log-*')):
                    break
                time.sleep(0.05)
            time.sleep(0.2)
            os.kill(os.getppid(), signal.SIGTERM)
            time.sleep(10)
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
        stub.write_text(WIRE.format(python=sys.executable, refusal=repr(REFUSAL),
                                    bodies=repr(dict(planted=PLANTED, shapes=SHAPES, mixed=MIXED, repeated=REPEATED,
                                                     counted=COUNTED, wide=WIDE))))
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

    def test_an_hour_whose_projections_select_no_failed_job_is_unknown(self):
        # Both projections have receipts through the hour's end, and no job in it failed.
        report, calls = self.run_case('none-failed', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, [])
        self.assertEqual((report['unknown_reasons'], report['failed_jobs_seen']), ([], 0))
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 'UNKNOWN')
        self.assertEqual((report['observed_result'], report['repositories'][REPO]['observed_result']),
                         ('UNKNOWN', 'UNKNOWN'))
        self.assertEqual([line['observed'] for line in self.printed], ['UNKNOWN'])
        # Control: the same projections with one failed job, whose log reads clean, give NO_OBSERVED.
        self.fresh_state()
        report, _ = self.run_case('quiet', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual((report['identifiable_job_log_coverage_percent'], report['observed_result']),
                         (100.0, 'NO_OBSERVED'))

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

    def buckets(self, lines):
        """Each rate-limit line of the log lines with its bucket, read as the collector reads a signed log."""
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        outcome = collector.log_outcome(lines)
        with mock.patch.object(collector, 'REAL_OWNERS', {'theorem-labs'}):
            return [(kind, line) for *_, kind, line in collector.classify_rate_limit_lines(
                outcome['matches'], {REPO}, outcome.get('test_output_at', ()), outcome.get('fixture_dump_at', ()))]

    # A real refusal is a refusal in any shape. Each of the next four lines was one at main, and was a fixture when
    # the collector read a line's shape before its real owner, installation or repository.
    def test_a_shell_trace_of_a_real_refusal_is_a_refusal(self):
        line = ("2026-12-31T05:00:00.0000000Z + out='gh: API rate limit exceeded for installation ID 170684165. "
                "(HTTP 403)'")
        self.assertEqual(self.buckets([line]), [('refusals', line)])

    def test_a_bullet_holding_a_real_refusal_is_a_refusal(self):
        line = '2026-12-31T05:00:00.0000000Z - gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)'
        self.assertEqual(self.buckets([line]), [('refusals', line)])

    def test_a_real_refusal_that_also_says_installation_2_of_3_is_a_refusal(self):
        line = ('2026-12-31T05:00:00.0000000Z installation 2 of 3: '
                'gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)')
        self.assertEqual(self.buckets([line]), [('refusals', line)])

    def test_a_real_secondary_limit_line_in_a_bazel_test_output_section_is_a_refusal(self):
        stamp = '2026-12-31T05:00:00.{:07d}Z '
        line = (stamp.format(1) + '    client_test.go:88: '
                'You have exceeded a secondary rate limit for theorem-labs/agent-infra')
        log = [stamp.format(0) + '==================== Test output for //client:client_test:', line,
               stamp.format(2) + '=' * 80]
        self.assertEqual(self.buckets(log), [('refusals', line)])

    def test_the_cited_fixture_lines_stay_fixtures(self):
        # theorem-labs/machcsl-linux-task job 163520312835, log line 2243: a unittest diff of a test's fake git error.
        diff = ("2026-12-30T19:48:24.8294500Z [0] +   'refs/tags/linux-grade-code/" + 'c' * 64 + "']] : "
                'git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 7.')
        planted = PLANTED.splitlines()
        self.assertEqual(self.buckets([diff] + planted), [('fixture_rate_limit_lines', line) for line in (
            diff, planted[1], planted[4], planted[5], planted[6])])

    def test_installation_below_a_million_is_a_fixture_and_a_real_one_is_a_refusal(self):
        error = ('2026-12-30T19:48:24.8294500Z git ls-remote: exit 128: '
                 'remote: API rate limit exceeded for installation ID 7.')
        for small in ('1', '7', '77', '12345', '999999'):
            line = error.replace('installation ID 7.', f'installation ID {small}.')
            self.assertEqual(self.buckets([line]), [('fixture_rate_limit_lines', line)])
        forms = ('gh: API rate limit exceeded for installation ID 1000000. (HTTP 403)',
                 'remote: API rate limit exceeded for installation ID 170684165.',
                 'HTTP 403: API rate limit exceeded for installation_id=170684165',
                 '{"message": "API rate limit exceeded for installation ID 170684165.", "installation_id": 170684165}',
                 # A real owner on the line decides before the test's installation does.
                 'git ls-remote git@github.com:theorem-labs/machcsl-linux-task.git: exit 128: '
                 'remote: API rate limit exceeded for installation ID 7.')
        real = [f'2026-12-30T09:00:0{index}.0000000Z {form}' for index, form in enumerate(forms)]
        self.assertEqual(self.buckets(real), [('refusals', line) for line in real])
        # "installation 2 of 3" counts installations and names none, so the line is a refusal, as at main.
        count = '2026-12-30T09:00:09.0000000Z installation 2 of 3: gh: API rate limit exceeded (HTTP 403)'
        self.assertEqual(self.buckets([count]), [('refusals', count)])

    def test_a_line_that_names_a_real_owner_installation_or_repository_is_a_refusal_in_any_shape(self):
        stamp = '2026-12-30T19:48:24.8294500Z '
        real = 'API rate limit exceeded for installation ID 170684165.'
        test = 'test_reads (test_release_tags.RefusalMarkTest.test_reads)'
        lines = [
            stamp + "[0] +   'git@github.com:theorem-labs/machcsl-linux-task.git']] : remote: " + real,
            stamp + '[0] -   remote: ' + real + ' repository=example/widgets',
            stamp + '[0] -   remote: API rate limit exceeded repository=example/widgets',
            stamp + '- remote: ' + real,
            stamp + '##[error]+ remote: ' + real,
            stamp + '    scan_test.go:399: the line "remote: ' + real + '" counted',
            stamp + '\tscan_test.go:12: ' + real,
            stamp + f'[1] FAIL: {test} [API rate limit exceeded for theorem-labs]',
            stamp + f'ERROR: {test} [{real}]',
            stamp + f'{test} [{real}] ... ok',
            stamp + f'{test} [{real}] ... ok \t',
            stamp + f"{test} ... skipped 'API rate limit exceeded for installation ID 170684165'",
            stamp + 'installation_id=7 gh: API rate limit exceeded (HTTP 403) repository=theorem-labs/x',
            stamp + '{"installation_id": 7, "message": "API rate limit exceeded for installation ID 170684165."}',
            stamp + 'API rate limit exceeded for installation ID 170684165 and then installation ID 7.',
            stamp + f'PASSED tests/test_read.py::test_reads[{real}]',
            # A known repository named in a GitHub URL, as an API path and as a git remote, with a test's installation.
            stamp + 'gh: API rate limit exceeded for installation ID 7 at https://api.github.com/repos/example/widgets/releases',
            stamp + "remote: API rate limit exceeded for installation ID 7 on 'git@github.com:example/widgets.git'",
        ]
        self.assertEqual(self.buckets(lines), [('refusals', line) for line in lines])
        # Control: the same URLs with an unknown repository leave the test's installation a fixture.
        unknown = [line.replace('example/widgets', 'example/other') for line in lines[-2:]]
        self.assertEqual(self.buckets(unknown), [('fixture_rate_limit_lines', line) for line in unknown])

    def test_a_known_repository_a_github_url_names_is_real_evidence_in_a_test_output_section(self):
        stamp = '2026-12-30T20:40:56.{:07d}Z '
        url = 'gh: API rate limit exceeded for {} (HTTP 403)'
        known = ('https://api.github.com/repos/example/widgets/releases', 'https://github.com:443/example/widgets',
                 'https://github.com/example/widgets/actions')
        other = ('https://api.github.com/repos/example/other/releases', 'https://api.example.net/repos/example/widgets',
                 'https://github.com/example/widgets-fork')
        lines = [stamp.format(index + 2) + url.format(target) for index, target in enumerate(known + other)]
        log = [stamp.format(1) + '==================== Test output for //.github:deploy_test (shard 1 of 6):', *lines,
               stamp.format(9) + '=' * 80]
        self.assertEqual(self.buckets(log), [('refusals', line) for line in lines[:3]]
                         + [('fixture_rate_limit_lines', line) for line in lines[3:]])

    def test_a_pytest_or_dumped_line_that_names_a_real_installation_reaches_the_scanner(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        stamp = '2026-12-31T02:17:26.{:07d}Z '
        real = 'API rate limit exceeded for installation ID 170684165.'
        log = [stamp.format(1) + 'plant: fixture rate-message:', stamp.format(2) + '  ' + real,
               stamp.format(3) + '  API rate limit exceeded',
               stamp.format(4) + f'PASSED tests/test_read.py::test_reads[{real}]',
               stamp.format(5) + 'PASSED tests/test_read.py::test_reads[API rate limit exceeded]',
               # A test ID that holds a URL with a query, which the collector redacts in the line it keeps.
               stamp.format(6) + 'PASSED t.py::test[API rate limit exceeded https://api.github.com/rate_limit?x=1 retry]']
        scanned = []

        def download(location, path):
            path.write_text('\n'.join(log) + '\n')

        def scan(args, **options):
            scanned.append(options['stdin'].read().decode())
            return subprocess.CompletedProcess(args, 0, b'{"records": [], "complete": true}', b'')

        with mock.patch.object(collector, 'ROOT', self.root), mock.patch.object(collector, 'SCANNER', 'scanner'), \
                mock.patch.object(collector.base, 'download_signed_actions_log', download), \
                mock.patch.object(subprocess, 'run', scan):
            outcome = collector.read_signed_outcome('https://fixture.actions.githubusercontent.com/log', {REPO})
        self.assertEqual(len(outcome['matches']), 5)
        # The header reaches the scanner, and so does each line that names a real installation; the other dumped and
        # pytest lines are blank.
        self.assertEqual(scanned[0].split('\n'), [log[0], log[1], '', log[3], '', '', ''])

    def test_a_pytest_result_line_is_a_fixture_and_one_with_more_after_its_result_is_not(self):
        stamp = '2026-12-31T01:47:52.0000000Z '
        words = 'API rate limit exceeded'
        fixtures = [stamp + f'tests/test_read.py::test_reads[{words}] PASSED                                  [ 50%]',
                    stamp + f'FAILED tests/test_read.py::ReadTest::test_reads[{words}]']
        refusals = [stamp + f'FAILED tests/test_read.py::test_live - RuntimeError: {words}',
                    stamp + f'FAILED tests/test_read.py::test_live[case] - RuntimeError: {words} [retry]',
                    stamp + f'PASSED tests/test_read.py::test_live then {words}']
        self.assertEqual(self.buckets(fixtures + refusals), [('fixture_rate_limit_lines', line) for line in fixtures]
                         + [('refusals', line) for line in refusals])
        # The collector redacts a URL's query, up to a blank, to "?[redacted]" in the line it keeps; the line is still
        # a pytest line, whether the query ends inside the test ID's brackets or at their end.
        queried = [stamp + f'PASSED t.py::test[{words} https://api.github.com/rate_limit?x=1 retry]',
                   stamp + f'FAILED t.py::test[{words} https://api.github.com/rate_limit?x=1]',
                   stamp + f't.py::test[{words} https://api.github.com/rate_limit?x=1] PASSED [ 50%]']
        self.assertEqual([kind for kind, _ in self.buckets(queried)], ['fixture_rate_limit_lines'] * 3)

    def test_bazel_test_output_lines_are_fixtures_and_real_lines_outside_stay_refusals(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        # theorem-labs/agent-infra job 163554146029: deploy_manual_writers_test's own output, a stubbed 403.
        stamp = '2026-12-30T20:40:56.01{:05d}Z '
        inside = [stamp.format(86364) + 'run 52463134306 could not be read: GitHub API rate limit exceeded, reset unknown',
                  stamp.format(88689) + 'gh: API rate limit exceeded (HTTP 403)']
        owner = stamp.format(88700) + 'GitHubError: GET repos/theorem-labs/agent-infra/x: gh: API rate limit exceeded for installation.'
        installation = stamp.format(88800) + 'gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)'
        after = ('2026-12-30T20:40:57.0000000Z HTTP 403: API rate limit exceeded for installation. If you reach out to '
                 'GitHub Support for help, please include the request ID 1E00:73149:235FC57:665417D:6B34D587')
        log = [stamp.format(82062) + 'INFO: From Testing //.github:deploy_manual_writers_test (shard 1 of 6):',
               stamp.format(82619) + '==================== Test output for //.github:deploy_manual_writers_test (shard 1 of 6):',
               *inside, owner, installation, stamp.format(99999) + '=' * 80, after]
        outcome = collector.log_outcome(log)
        self.assertEqual(outcome, dict(matches=inside + [owner, installation, after], test_output_at=[0, 1, 2, 3]))
        self.assertEqual(self.buckets(log), [
            ('fixture_rate_limit_lines', inside[0]), ('fixture_rate_limit_lines', inside[1]), ('refusals', owner),
            ('refusals', installation), ('refusals', after)])
        # With the section rule off, the same lines are refusals.
        self.assertEqual(self.buckets(log[2:-2] + log[-1:]), [('refusals', line) for line in outcome['matches']])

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

    def test_a_line_that_says_installation_2_of_3_names_no_installation_to_the_scanner_or_the_classifier(self):
        report, calls = self.run_case('counted', scanner=str(self.root / 'clean-scanner'))
        lines = COUNTED.splitlines()
        # The fixture line names no test installation by which the Go scanner would drop it, so it reaches the scanner
        # blank; the refusal reaches it as the log holds it.
        self.assertEqual((self.root / 'scanned').read_text().splitlines(), [lines[0], ''])
        cell = report['repositories'][REPO]
        self.assertEqual([entry['matched_line'] for entry in cell['refusals']], [lines[0]])
        self.assertEqual([entry['matched_line'] for entry in cell['fixture_rate_limit_lines']], [lines[1]])

    def test_the_same_stamped_line_inside_and_after_a_dump_or_test_output_section_is_a_fixture_then_a_refusal(self):
        # The reviewer's control: the same stamped line inside a dump or section and after it. A text found in a dump
        # or section made every copy a fixture, and the scanner read every copy blank.
        report, calls = self.run_case('repeated', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        cell = report['repositories'][REPO]
        lines = REPEATED.splitlines()
        self.assertEqual([entry['matched_line'] for entry in cell['fixture_rate_limit_lines']], [lines[1], lines[5]])
        self.assertEqual([entry['matched_line'] for entry in cell['refusals']], [lines[3], lines[7]])
        self.assertEqual((report['refusals_found'], report['observed_result']), (2, 'OBSERVED'))
        self.assertEqual((self.root / 'scanned').read_text().splitlines(),
                         [lines[0], '', lines[2], lines[3], lines[4], '', lines[6], lines[7]])

    def test_a_fixture_a_script_dumps_under_its_header_is_no_refusal(self):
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
        self.assertEqual(self.buckets(planted + [after] + lone + ended + longer + indented), [
            ('fixture_rate_limit_lines', planted[1]), ('refusals', after), ('refusals', lone[1]),
            ('refusals', ended[2]), ('refusals', longer[1]), ('refusals', indented[1])])
        # A dumped line that names a real installation is a refusal.
        real = '2026-12-31T02:17:26.0995520Z   API rate limit exceeded for installation ID 170684165.'
        self.assertEqual(self.buckets([planted[0], real]), [('refusals', real)])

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

    def test_a_permission_403_whose_errors_say_rate_limited_or_too_many_requests_counts(self):
        report, calls = self.run_case('mixed')
        cell = report['repositories'][REPO]
        lines = MIXED.splitlines()
        # The collector selects GraphQL's RATE_LIMITED and counts it, permission phrase or not; the Go scanner counts
        # both answers.
        self.assertEqual([entry['matched_line'] for entry in cell['refusals']], [lines[5]])
        self.assertEqual([[record['Class'] for record in scan['records']] for scan in cell['job_log_scans']],
                         [['unclassified', 'unclassified']])
        self.assertEqual((report['job_log_scan_refusals'], report['observed_result']), (2, 'OBSERVED'))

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

    def test_a_signed_log_with_over_16_mib_of_rate_limit_lines_is_unknown_and_its_read_keeps_no_more(self):
        report, calls = self.run_case('all-matching', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {'signed job log has over 16 MiB of rate-limit lines': 1})
        self.assertEqual((report['logs_read'], report['observed_result']), (0, 'UNKNOWN'))
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        # Exactly 16 MiB of rate-limit lines are kept whole; one byte more is over the limit.
        prefix = '2026-12-30T00:59:50Z gh: API rate limit exceeded (HTTP 403) '
        lines = [f'{prefix}{index:068d}' for index in range(8 * 2 ** 14)]
        self.assertEqual(sum(len(line) for line in lines), 16 * 2 ** 20)
        self.assertEqual(len(collector.log_outcome(lines)['matches']), len(lines))
        lines[-1] += 'x'
        with self.assertRaisesRegex(RuntimeError, '^signed job log has over 16 MiB of rate-limit lines$'):
            collector.log_outcome(lines)
        # The read stops at the limit: 40 MiB of rate-limit lines take under twice the limit at their peak.
        del lines
        tracemalloc.start()
        try:
            with self.assertRaises(RuntimeError):
                collector.log_outcome(f'{prefix}{index:068d}' for index in range(20 * 2 ** 14))
            peak = tracemalloc.get_traced_memory()[1]
        finally:
            tracemalloc.stop()
        self.assertLess(peak, 32 * 2 ** 20)

    def test_a_signed_log_is_read_a_line_at_a_time_up_to_16_mib_and_an_empty_one_is_unknown(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_inputs as inputs
        log = self.root / 'log'
        # Whitespace is Unicode's: a no-break space, a line separator and an ideographic space are no content.
        for body in (b'', b'\n', b' \r\n\t\n', '\u00a0\n\u2028\u3000\r\n'.encode()):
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
        # A bare CR is no line end for the bound: 16 MiB and a CR at the log's end, or before more text, is over it.
        for body in (b'x' * limit + b'\r', b'x' * limit + b'\rnext\n'):
            log.write_bytes(b'first\n' + body)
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

    def test_a_line_the_scanner_reads_only_in_part_leaves_the_scan_incomplete(self):
        report, _ = self.run_case('wide', scanner=str(self.root / 'clean-scanner'))
        scan = report['repositories'][REPO]['job_log_scans'][0]
        reason = 'scanner input has a line of 64 KiB or more, which the scanner reads only in part'
        self.assertEqual((scan['scan_complete'], scan.get('reason')), (False, reason))
        self.assertEqual((report['job_log_scans_unavailable'], report['refusals_found']), (1, 1))
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        limit, stamp = 64 * 1024, '2026-12-30T00:59:50Z '
        logs = [
            # The scanner's buffer holds the line and its LF, and the log's last line with no LF.
            ('a' * (limit - 1) + '\n', True), ('a' * (limit - 1), True),
            ('a' * limit + '\n', False), ('a' * limit, False),
            # A CR before the LF fills the buffer too. The scanner loses only the CR, but the count errs to UNKNOWN.
            ('a' * (limit - 1) + '\r\n', False),
            # Bytes fill the buffer, not characters.
            ('\u00e9' * (limit // 2) + '\n', False),
            # A bare CR ends a line for Python, not for the scanner.
            ('a' * (limit // 2) + '\r' + 'b' * (limit // 2) + '\n', False),
            # A dumped line reaches the scanner blank, so its length cuts nothing.
            (stamp + 'plant: fixture wide:\n' + stamp + '  API rate limit exceeded ' + 'a' * limit + '\n', True)]
        complete = []

        def scan(args, **options):
            return subprocess.CompletedProcess(args, 0, b'{"records": [], "complete": true}', b'')

        for text, _ in logs:
            def download(location, path, text=text):
                path.write_bytes(text.encode())

            with mock.patch.object(collector, 'ROOT', self.root), mock.patch.object(collector, 'SCANNER', 'scanner'), \
                    mock.patch.object(collector.base, 'download_signed_actions_log', download), \
                    mock.patch.object(subprocess, 'run', scan):
                outcome = collector.read_signed_outcome('https://fixture.actions.githubusercontent.com/log', {REPO})
            complete.append(outcome['dispatch_scan_complete'])
        self.assertEqual(complete, [whole for _, whole in logs])

    def test_missing_api_log_of_a_job_with_steps_or_an_unread_store_stays_unknown(self):
        for case, error in (('missing-ran', None), ('missing-unread', 'event-store query exited 1'),
                            ('missing-none', None), ('missing-other', None),
                            ('missing-null', 'event store returned a malformed job row')):
            with self.subTest(case=case):
                self.fresh_state()
                report, calls = self.run_case(case, scanner=str(self.root / 'clean-scanner'))
                self.assertEqual(calls, ['api 11', 'broker'])
                self.assertEqual(report['unknown_by_reason'], {'GitHub API HTTP 404': 1})
                self.assertEqual((report['no_log_jobs'], report['repositories'][REPO]['no_log_jobs']), (0, []))
                self.assertEqual(report.get('no_log_check_error'), error)

    def test_a_signed_storage_404_of_a_job_that_ran_no_step_stays_unknown(self):
        report, calls = self.run_case('signed-missing', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {'signed job log HTTP 404': 1})
        self.assertEqual((report['no_log_jobs'], report.get('no_log_check_error')), (0, None))

    def test_a_job_that_ran_no_step_and_answers_api_404_has_no_log(self):
        report, calls = self.run_case('missing', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker'])
        self.assertEqual(report['unknown_by_reason'], {})
        self.assertEqual((report['failed_jobs_seen'], report['no_log_jobs'], report['jobs_with_log']), (1, 1, 0))
        self.assertEqual(report['identifiable_job_log_coverage_percent'], 'UNKNOWN')
        self.assertEqual(report['repositories'][REPO]['no_log_jobs'], [dict(
            job_url='https://github.com/example/widgets/actions/runs/91/job/11', status='NO_LOG',
            reason='GitHub API HTTP 404', evidence=dict(
                repository='example/widgets', event_rows=1, runner_name='', steps=0, steps_read=1, steps_present=1,
                started_at='2026-12-30 00:59:00.000', completed_at='2026-12-30 00:59:00.000'))])

    def test_an_api_404_of_a_job_whose_delivery_omitted_its_steps_or_predates_the_steps_column_stays_unknown(self):
        # 'missing-omitted': the delivery held no step array (steps_present 0). 'missing-legacy': the row was written
        # before the store kept steps_present (null). Both read as no step and no runner, yet show no step list.
        for case in ('missing-omitted', 'missing-legacy'):
            with self.subTest(case=case):
                self.fresh_state()
                report, calls = self.run_case(case, scanner=str(self.root / 'clean-scanner'))
                self.assertEqual(calls, ['api 11', 'broker'])
                self.assertEqual(report.get('no_log_check_error'), None)
                self.assertEqual((report['no_log_jobs'], report['repositories'][REPO]['no_log_jobs']), (0, []))
                self.assertEqual(report['unknown_by_reason'], {'GitHub API HTTP 404': 1})

    def test_two_api_404s_of_one_pass_are_checked_in_one_store_read(self):
        report, calls = self.run_case('missing-two', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'api 12', 'broker'])
        # One read asks for both jobs: the stub fails a read whose IN list is not (11, 12).
        self.assertEqual((self.root / 'step-queries').read_text().splitlines(), ['read'])
        self.assertEqual(report.get('no_log_check_error'), None)
        self.assertEqual((report['failed_jobs_seen'], report['no_log_jobs'], report['jobs_with_log']), (2, 1, 1))
        # Job 11 ran no step and has no log; job 12 ran 48 steps, so its API 404 stays an unread log.
        self.assertEqual([log['job_url'][-2:] for log in report['repositories'][REPO]['no_log_jobs']], ['11'])
        self.assertEqual(report['repositories'][REPO]['unknown_logs'], [dict(
            job_url='https://github.com/example/widgets/actions/runs/91/job/12', status='UNKNOWN',
            reason='GitHub API HTTP 404')])

    def test_each_no_log_condition_alone_keeps_the_job_unknown(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        fact = dict(repository='example/widgets', event_rows=1, runner_name='', steps=0, steps_read=1, steps_present=1,
                    started_at='2026-12-30 00:59:00.000', completed_at='2026-12-30 00:59:00.000')
        self.assertTrue(collector.ran_no_step(fact, 'Example/Widgets'))
        for change in (dict(repository='example/other'), dict(runner_name='GitHub Actions 1000338018'),
                       dict(steps=48), dict(steps_read=0), dict(steps_present=0), dict(steps_present=None),
                       dict(started_at=None, completed_at=None), dict(completed_at='2026-12-30 01:20:00.000')):
            with self.subTest(change=change):
                self.assertFalse(collector.ran_no_step(fact | change, REPO))
        row = dict(job_id=11, repository='Example/Widgets', runner_name='', steps=0, steps_read=1, steps_present=1,
                   started_at='2026-12-30 00:59:00.000', completed_at='2026-12-30 00:59:00.000')
        with mock.patch.object(collector.base, 'event_rows', lambda sql: [row, row]):
            self.assertEqual(collector.job_step_facts({11: REPO}), {11: fact | dict(event_rows=2)})
        # Completed rows of one job that disagree give no fact, so the job stays unknown.
        with mock.patch.object(collector.base, 'event_rows', lambda sql: [row, row | dict(steps=48)]):
            self.assertEqual(collector.job_step_facts({11: REPO}), {})
        with mock.patch.object(collector.base, 'event_rows', lambda sql: [row, row | dict(steps_present=None)]):
            self.assertEqual(collector.job_step_facts({11: REPO}), {})
        # A steps_present of 0 or null is the store's value.
        for present in (0, None):
            with mock.patch.object(collector.base, 'event_rows', lambda sql, present=present: [
                    row | dict(steps_present=present)]):
                self.assertEqual(collector.job_step_facts({11: REPO}), {11: fact | dict(steps_present=present)})
        # A start and end that are null are the store's values.
        with mock.patch.object(collector.base, 'event_rows', lambda sql: [row | dict(started_at=None, completed_at=None)]):
            self.assertEqual(collector.job_step_facts({11: REPO}),
                             {11: fact | dict(started_at=None, completed_at=None)})
        # A field not of its column's type makes the whole answer malformed, so each asked job stays unknown.
        for change in (dict(job_id=True), dict(job_id=0), dict(job_id='11'), dict(job_id=1e309), dict(steps=0.0),
                       dict(steps=False), dict(steps=-1), dict(steps_read=None), dict(steps_read='1'),
                       dict(steps_present=True), dict(steps_present=2), dict(steps_present='1'),
                       dict(repository=None), dict(runner_name=0), dict(started_at=''), dict(completed_at=1)):
            with self.subTest(change=change), \
                    mock.patch.object(collector.base, 'event_rows', lambda sql, change=change: [row, row | change]):
                with self.assertRaisesRegex(RuntimeError, '^event store returned a malformed job row$'):
                    collector.job_step_facts({11: REPO})
        # Each asked job is read in one query.
        queries = []

        def two_jobs(sql):
            queries.append(sql)
            return [row, row | dict(job_id=12, steps=3)]

        with mock.patch.object(collector.base, 'event_rows', two_jobs):
            self.assertEqual(collector.job_step_facts({12: REPO, 11: REPO}), {11: fact, 12: fact | dict(steps=3)})
        self.assertEqual(len(queries), 1)
        self.assertIn('WHERE job_id IN (11, 12) AND', queries[0])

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

        report = dict(hour_end_utc=self.end.isoformat().replace('+00:00', 'Z'), phase='final', actions_job_tokens=dict(
            failed_jobs_seen=10, no_log_jobs=2, logs_read=7, identifiable_job_log_coverage_percent=87.5,
            charged_requests=8, observed_result='UNKNOWN', refusals_found=0, job_log_scan_refusals=0,
            job_log_scans_unavailable=0))
        collector.write_json(self.slot / 'actions-report.json', report)
        with mock.patch.object(subprocess, 'run', run):
            collector.notify_exception(self.slot, 'agent://recipient', 'gs://evidence/prefix')
        self.assertIn('Read 7 of 8 identifiable failed-job logs (87.5%). 2 failed jobs ran no step and have no log. ',
                      sent[-1])
        self.assertNotIn('no-log check', sent[-1])

    def test_a_coverage_shortfall_after_a_notice_is_told_once_and_the_stamp_stays(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        sent, uploads = [], []

        def run(args, **options):
            if args[0] == 'gcloud':
                uploads.append(args[-1])
                return subprocess.CompletedProcess(args, 0, '', '')
            sent.append(options['input'])
            return subprocess.CompletedProcess(args, 0, '{"payload": "sent"}', '')

        tokens = dict(failed_jobs_seen=10, no_log_jobs=2, logs_read=8, identifiable_job_log_coverage_percent=100.0,
                      charged_requests=10, observed_result='OBSERVED', refusals_found=1, job_log_scan_refusals=0,
                      job_log_scans_unavailable=0)
        report = dict(hour_end_utc=self.end.isoformat().replace('+00:00', 'Z'), phase='final',
                      actions_job_tokens=tokens)
        stamp = self.slot / 'actions-notified.json'

        def notify(**change):
            tokens.update(change)
            collector.write_json(self.slot / 'actions-report.json', report)
            with mock.patch.object(subprocess, 'run', run):
                collector.notify_exception(self.slot, 'agent://recipient', 'gs://evidence/prefix')

        # The first pass reads 8 of the 8 logs; two API 404s ran no step. The notice tells the refusal line.
        notify()
        self.assertEqual(len(sent), 1)
        first_stamp = json.loads(stamp.read_text())
        # A later pass of the hour loses the evidence of the two API 404s: 8 of 10 logs, and the same refusal line.
        notify(no_log_jobs=0, identifiable_job_log_coverage_percent=80.0, observed_result='OBSERVED',
               no_log_check_error='event-store query exited 1')
        self.assertEqual(len(sent), 2)
        self.assertIn('Read 8 of 10 identifiable failed-job logs (80.0%). The no-log check failed (event-store query '
                      'exited 1), so its API 404s stay unread. 1 refusal lines. ', sent[-1])
        self.assertTrue(uploads[-1].endswith('-actions-report-1-refusal-lines-0-records-0-unscanned-low-coverage.json'))
        self.assertEqual((first_stamp['low_coverage'], json.loads(stamp.read_text())['low_coverage']), (False, True))
        # The shortfall is told once: another pass with the same counts and coverage sends nothing.
        notify()
        self.assertEqual(len(sent), 2)
        # A stamp from before the stamp recorded low coverage does not say it was told, so it is told once more.
        legacy = json.loads(stamp.read_text())
        del legacy['low_coverage']
        collector.write_json(stamp, legacy)
        notify()
        self.assertEqual(len(sent), 3)
        self.assertIs(json.loads(stamp.read_text())['low_coverage'], True)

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

    def test_a_read_again_is_due_ten_minutes_after_its_pass_and_never_starts_after_the_wait_ends(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        path = self.slot / 'actions-report.json'
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        with mock.patch.dict(os.environ, self.environment('stuck')), mock.patch.object(sys, 'argv', argv), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            report = json.loads(path.read_text())
            until = dt.datetime.fromisoformat(report['actions_job_tokens']['projection_wait_until_utc'])
            minutes = dt.timedelta(minutes=1)
            for last_pass, restart, delivery, expected in (
                    # A restart five minutes before the wait ends reads the pass due two minutes before its end.
                    (until - 12 * minutes, until - 5 * minutes, 0 * minutes, [until - 2 * minutes]),
                    # A restart one minute after a pass waits nine minutes, for the read due ten minutes after it.
                    (until - 60 * minutes, until - 59 * minutes, 0 * minutes,
                     [until - 50 * minutes, until - 40 * minutes, until - 30 * minutes, until - 20 * minutes,
                      until - 10 * minutes, until]),
                    # A delivery of the saved pass that passes the wait's end leaves the read due before it unread.
                    (until - 30 * minutes, until - 15 * minutes, 20 * minutes, []),
                    # A restart after the wait's end reads nothing, though the saved pass's next read was due before.
                    (until - 14 * minutes, until + minutes, 0 * minutes, [])):
                with self.subTest(restart=restart):
                    report['actions_job_tokens']['read_at_utc'] = last_pass.isoformat().replace('+00:00', 'Z')
                    collector.write_json(path, report)
                    clock, reads = [restart], []
                    store_hour = collector.store_hour

                    def sleep(seconds):
                        clock[0] += dt.timedelta(seconds=seconds)

                    def deliver(slot):
                        clock[0] += delivery
                        return True

                    def read(end, phase, stored=None):
                        reads.append(clock[0])
                        return store_hour(end, phase, stored)

                    with mock.patch.object(collector, 'clock_utc', lambda: clock[0]), \
                            mock.patch.object(collector, 'time', mock.Mock(sleep=sleep)), \
                            mock.patch.object(collector, 'store_hour', read):
                        collector.run_hour(self.end, on_wait=deliver)
                    self.assertEqual(reads, expected)
                    self.assertLessEqual(dt.datetime.fromisoformat(
                        json.loads(path.read_text())['actions_job_tokens']['read_at_utc']), until)

    def test_watch_delivers_a_pass_before_it_reads_again_and_waits_for_a_late_dispatch_report(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector

        class Stop(BaseException):
            pass

        clock = [self.end + dt.timedelta(minutes=10)]
        run, sends, reads = self.transport(clock)
        dispatch_report = self.slot / 'report.json'
        written = dispatch_report.read_text()
        dispatch_report.unlink()
        resume = collector.resume_deferred

        def sleep(seconds):
            clock[0] += dt.timedelta(seconds=seconds)
            # The Dispatch report writer writes the hour's report 50 minutes after the hour.
            if clock[0] >= self.end + dt.timedelta(minutes=50) and not dispatch_report.exists():
                dispatch_report.write_text(written)

        def resume_deferred(before, recipient, prefix):
            # The test ends when the watch reaches the next hour.
            if before > self.end:
                raise Stop
            return resume(before, recipient, prefix)

        argv = ['actions_refusal_collector.py', 'watch',
                *self.arguments(scanner=str(self.root / 'clean-scanner'))[1:],
                '--recipient', 'agent://recipient', '--evidence-prefix', 'gs://evidence/prefix']
        # A two-hour wait keeps the test short; the six-hour end is checked by the stay-behind tests.
        with mock.patch.dict(os.environ, self.environment('stuck-refusal')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'PROJECTION_WAIT', dt.timedelta(hours=2)), \
                mock.patch.object(collector, 'clock_utc', lambda: clock[0]), \
                mock.patch.object(collector, 'time', mock.Mock(sleep=sleep)), \
                mock.patch.object(collector, 'resume_deferred', resume_deferred), \
                mock.patch.object(subprocess, 'run', run), \
                contextlib.redirect_stdout(io.StringIO()) as out, self.assertRaises(Stop):
            collector.main()
        minute = dt.timedelta(minutes=1)
        # The first final pass, 45 minutes after the hour, finds no Dispatch report. Its delivery is tried again at
        # the recheck, and its one notice goes out before the next read; the reads again follow every ten minutes.
        self.assertIn(f'{self.slot.name} Actions consolidation pending the Dispatch report', out.getvalue())
        self.assertEqual(sends, [(self.end + 55 * minute, 2)])
        self.assertEqual(reads, [self.end + n * minute for n in (15, 45, *range(55, 120, 10))])
        report = json.loads((self.slot / 'actions-report.json').read_text())['actions_job_tokens']
        self.assertEqual((report['refusals_found'], report['observed_result']), (1, 'OBSERVED'))

    def test_a_deferred_hour_tries_a_failed_delivery_again_before_it_reads_again(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        hour, minute = dt.timedelta(hours=1), dt.timedelta(minutes=1)
        clock = [self.end + hour]
        # The first upload fails, and each send takes four minutes.
        run, sends, reads = self.transport(clock, failed_uploads=1, send=4 * minute)

        def sleep(seconds):
            clock[0] += dt.timedelta(seconds=seconds)

        # The settings main() makes from its arguments; resume_deferred runs as the watch runs it.
        settings = dict(ROOT=self.root, SCANNER=str(self.root / 'clean-scanner'), PACED_OWNER='paced-fixture',
                        PACED_INSTALLATION=43, HOURLY_REQUEST_CAP=300,
                        HOURLY_CAP_HOLD='installation 43 reached the 300-request UTC hourly cap')
        with contextlib.ExitStack() as stack:
            for name, value in settings.items():
                stack.enter_context(mock.patch.object(collector, name, value))
            stack.enter_context(mock.patch.object(collector.base, 'BROKER_PROFILE', 'TEST_PROFILE'))
            collector.initialize()
            with contextlib.closing(collector.ledger()) as db, db:
                db.execute('INSERT INTO deferred_reports (report_hour, capture_id) VALUES (?, ?)',
                           (collector.base.iso(self.end), 'capture'))
            # Hourly reads again keep the test short.
            with mock.patch.dict(os.environ, self.environment('stuck-refusal')), \
                    mock.patch.object(collector, 'PROJECTION_RECHECK', hour), \
                    mock.patch.object(collector, 'clock_utc', lambda: clock[0]), \
                    mock.patch.object(collector, 'time', mock.Mock(sleep=sleep)), \
                    mock.patch.object(subprocess, 'run', run), \
                    contextlib.redirect_stdout(io.StringIO()) as out:
                collector.resume_deferred(self.end + hour, 'agent://recipient', 'gs://evidence/prefix')
        # The first pass's upload fails; the pass stays as written and its delivery is tried again an hour later. Its
        # one notice goes out then, after one read, and the next read starts once the four-minute send ends.
        self.assertIn('Actions report delivery pending (RuntimeError): Actions exception report upload exited 1',
                      out.getvalue())
        self.assertEqual(sends, [(self.end + 2 * hour + 4 * minute, 1)])
        self.assertEqual(reads, [self.end + hour] + [self.end + n * hour + 4 * minute for n in (2, 3, 4, 5)])
        report = json.loads((self.slot / 'actions-report.json').read_text())['actions_job_tokens']
        self.assertEqual((report['refusals_found'], report['observed_result']), (1, 'OBSERVED'))

    def test_a_late_receipt_of_a_job_of_the_hour_does_not_end_the_wait(self):
        report, _ = self.run_case('late-receipt', scanner=str(self.root / 'clean-scanner'))
        workflow = report['sources']['workflow_job_completions']
        # The projection's one receipt after the hour end is a job of the hour's, 61 minutes after the hour end. The
        # hour after the hour end holds no receipt, so the projection may still lack the hour's last jobs.
        self.assertEqual(report.get('projection_wait_until_utc'),
                         (self.end + dt.timedelta(hours=6)).isoformat().replace('+00:00', 'Z'))
        self.assertEqual(workflow['latest_receipt_utc'],
                         (self.end + dt.timedelta(minutes=61)).isoformat().replace('+00:00', 'Z'))
        self.assertIsNone(workflow['receipt_after_hour_end_utc'])

    def test_a_repository_seen_only_in_passing_jobs_stays_known_when_a_later_pass_cannot_read_the_projection(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        path = self.slot / 'actions-report.json'
        line = '2026-12-30T00:59:51Z gh: API rate limit exceeded for repo=example/quiet (HTTP 403)'
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        # Hourly reads again keep the test short.
        with mock.patch.dict(os.environ, self.environment('named-quiet')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'PROJECTION_RECHECK', dt.timedelta(hours=1)), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            first = json.loads(path.read_text())['actions_job_tokens']
            reads, _ = self.watch_hour(collector)
        last = json.loads(path.read_text())['actions_job_tokens']
        # The first pass saw example/quiet, which has no failed job, so the line that names it is a refusal.
        self.assertEqual([entry['matched_line'] for entry in first['repositories'][REPO]['refusals']], [line])
        # Each read again fails to read the workflow-job projection, and the line stays a refusal.
        self.assertGreaterEqual(reads, 2)
        self.assertIn('workflow_job_completions read failed (event-store query exited 1)', last['unknown_reasons'])
        self.assertEqual([entry['matched_line'] for entry in last['repositories'][REPO]['refusals']], [line])
        self.assertEqual((last['refusals_found'], last['observed_result']), (1, 'OBSERVED'))

    def test_a_late_job_log_is_requested_once_across_the_passes_of_its_hour(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        # Hourly reads again keep the test short.
        with mock.patch.dict(os.environ, self.environment('stuck-late')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'PROJECTION_RECHECK', dt.timedelta(hours=1)), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            reads, _ = self.watch_hour(collector)
        # The projection holds the late job 12 from its second read on, and the wait reads it at least twice after.
        self.assertGreaterEqual(reads, 3)
        requests = [call for call in self.trace.read_text().splitlines() if call.startswith('api ')]
        self.assertEqual(requests, ['api 11', 'api 12'])

    def test_the_hourly_request_cap_counts_the_first_pass_and_the_reads_again_together(self):
        _, calls, passes, report = self.capped_passes()
        self.assertEqual(passes, 6)
        # The first pass's request of job 11 fills the cap of one request in the UTC hour, so no read again requests
        # the late job 12.
        self.assertEqual([call for call in calls if call.startswith('api ')], ['api 11'])
        self.assertEqual(report['unknown_by_reason'], {'installation 42 reached the 1-request UTC hourly cap': 1})
        self.assertEqual(report['deferred_job_logs'], 1)

    def test_a_late_job_the_cap_holds_makes_no_broker_read_on_the_later_passes_of_its_hour(self):
        first, calls, passes, report = self.capped_passes()
        # The first pass reads the paced owner's credential once and requests job 11, as main's one pass of the hour
        # does. The reads again find the late job 12 while the cap is full, so none asks the broker, which would mint
        # a GitHub installation token for each read.
        self.assertEqual(first.count('broker'), 1)
        self.assertEqual(calls.count('broker'), 1)
        self.assertGreaterEqual(passes, 3)
        self.assertEqual(report['unknown_by_reason'], {'installation 42 reached the 1-request UTC hourly cap': 1})

    def capped_passes(self):
        """Read the hour with a cap of one request for the paced installation 42: the first pass a minute after the hour
        that follows the report's hour, and the reads again five minutes apart until the wait ends half an hour into
        that hour, so every pass falls in one UTC hour. The projection holds the late job 12 from its second read on.
        Return the calls of the first pass, the calls of all passes, the number of passes and the last report."""
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        minute = dt.timedelta(minutes=1)
        clock = [self.end + 61 * minute]

        def sleep(seconds):
            clock[0] += dt.timedelta(seconds=seconds)

        argv = ['actions_refusal_collector.py',
                *self.arguments(scanner=str(self.root / 'clean-scanner'), cap='1', paced=('example', '42'))]
        with mock.patch.dict(os.environ, self.environment('stuck-late')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'PROJECTION_RECHECK', 5 * minute), \
                mock.patch.object(collector, 'PROJECTION_WAIT', 90 * minute), \
                mock.patch.object(collector, 'clock_utc', lambda: clock[0]), \
                mock.patch.object(collector, 'time', mock.Mock(sleep=sleep)), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
            first = self.trace.read_text().splitlines()
            collector.run_hour(self.end)
        report = json.loads((self.slot / 'actions-report.json').read_text())['actions_job_tokens']
        passes = len((self.root / 'projection-reads').read_text().splitlines())
        return first, self.trace.read_text().splitlines(), passes, report

    def transport(self, clock, failed_uploads=0, send=dt.timedelta()):
        """Stub only the delivery transport, gcloud's upload and envoy's send, on the test's clock; every other command
        runs. Each send records its time and how many workflow-job projection reads came before it, and each such
        read records its time."""
        real, sends, reads, failures = subprocess.run, [], [], [failed_uploads]

        def run(args, **options):
            if args[0] == 'gcloud':
                if failures[0]:
                    failures[0] -= 1
                    return subprocess.CompletedProcess(args, 1, '', 'upload failed')
                return subprocess.CompletedProcess(args, 0, '', '')
            if args[0] == 'envoy':
                clock[0] += send
                sends.append((clock[0], len(reads)))
                return subprocess.CompletedProcess(args, 0, '{"payload": "sent"}', '')
            if args[0] == 'tq' and 'FROM events.ci_jobs_public' in args[-1] and 'steps_read' not in args[-1]:
                reads.append(clock[0])
            return real(args, **options)

        return run, sends, reads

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

    def outside_tree(self):
        """A directory outside scratch that holds a file, which no sweep of scratch may remove."""
        outside = self.root / 'outside'
        outside.mkdir()
        (outside / 'keep').write_text('kept')
        return outside

    def test_the_scratch_sweep_removes_a_link_as_a_link_and_never_what_it_points_to(self):
        for place in ('scratch', 'inside'):
            with self.subTest(link=place):
                self.fresh_state()
                outside = self.outside_tree()
                scratch = self.root / 'scratch'
                if place == 'scratch':
                    scratch.symlink_to(outside, target_is_directory=True)
                else:
                    (scratch / 'actions-log-old').mkdir(parents=True)
                    (scratch / 'actions-log-old' / 'log').write_text('left by a killed run')
                    (scratch / 'directory').symlink_to(outside, target_is_directory=True)
                    (scratch / 'file').symlink_to(outside / 'keep')
                self.run_case('quiet', scanner=str(self.root / 'clean-scanner'))
                self.assertEqual([(path.name, path.read_text()) for path in outside.iterdir()], [('keep', 'kept')])
                self.assertFalse(scratch.is_symlink())
                self.assertEqual(list(scratch.iterdir()), [])

    def test_the_scratch_sweep_leaves_a_directory_on_another_mount_with_all_it_holds(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        scratch = self.root / 'scratch'
        (scratch / 'actions-log-old').mkdir(parents=True)
        (scratch / 'actions-log-old' / 'log').write_text('left by a killed run')
        (scratch / 'mounted' / 'deeper').mkdir(parents=True)
        (scratch / 'mounted' / 'deeper' / 'keep').write_text('kept')
        mounted = (scratch / 'mounted').stat().st_ino
        real = getattr(collector, 'mount_id', lambda fd: None)

        def mount_id(fd):
            # A bind mount from the same file system has its source's device, so only its mount ID tells it apart.
            return 'bind mount' if os.fstat(fd).st_ino == mounted else real(fd)

        argv = ['actions_refusal_collector.py', *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        with mock.patch.dict(os.environ, self.environment('quiet')), mock.patch.object(sys, 'argv', argv), \
                mock.patch.object(collector, 'mount_id', mount_id, create=True), \
                contextlib.redirect_stdout(io.StringIO()):
            collector.main()
        self.assertEqual(sorted(str(path.relative_to(scratch)) for path in scratch.rglob('*')),
                         ['mounted', 'mounted/deeper', 'mounted/deeper/keep'])

    def test_the_scratch_sweep_leaves_a_bind_mount_with_all_it_holds(self):
        # A bind mount needs a user and mount namespace. Where the sandbox gives none, the test above stands in.
        unshare, mount = shutil.which('unshare'), shutil.which('mount')
        if not unshare or not mount or subprocess.run([unshare, '-rm', 'true'], capture_output=True).returncode:
            self.skipTest('no user and mount namespace for a bind mount')
        outside = self.outside_tree()
        mounted = self.root / 'scratch' / 'mounted'
        mounted.mkdir(parents=True)
        command = [unshare, '-rm', 'sh', '-c', '"$1" --bind "$2" "$3" && shift 3 && exec "$@"', 'sh', mount,
                   str(outside), str(mounted), sys.executable, '-B', str(HERE / 'actions_refusal_collector.py'),
                   *self.arguments(scanner=str(self.root / 'clean-scanner'))]
        result = subprocess.run(command, env=os.environ | self.environment('quiet'), capture_output=True, text=True,
                                timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([(path.name, path.read_text()) for path in outside.iterdir()], [('keep', 'kept')])

    def test_a_terminated_run_exits_and_removes_its_download(self):
        result = self.invoke('terminated', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(result.returncode, 143, result.stderr)
        download = Path((self.root / 'output-paths').read_text().split()[0])
        self.assertEqual(download.parent.parent, self.root / 'scratch')
        self.assertFalse(download.parent.exists())

    def test_a_second_stop_request_waits_with_the_first_and_keeps_the_lock(self):
        result = self.invoke('terminated-twice', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(result.returncode, 143, result.stderr)
        self.assertEqual((self.root / 'lock-after-stop').read_text(), 'held')
        self.assertEqual(list(self.root.glob('scratch/*')), [])

    def test_a_read_that_finished_before_a_stop_request_is_kept_and_the_next_run_sends_no_second_request(self):
        clean = str(self.root / 'clean-scanner')
        stopped = self.invoke('terminated-after-scan', scanner=clean)
        self.assertEqual(stopped.returncode, 143, stopped.stderr)
        report, calls = self.run_case('terminated-after-scan', scanner=clean)
        # One log request for each job over both runs: the next run reuses job 12's finished read, and job 11's
        # request, which the stop interrupted, stays unsettled, as after a kill.
        self.assertEqual(calls, ['api 11', 'api 12', 'broker', 'scan', 'signed 12'])
        scans = {scan['job_id']: scan for scan in report['repositories'][REPO]['job_log_scans']}
        self.assertEqual((scans[12]['records'], scans[12]['scan_complete']), ([], True))
        self.assertEqual([entry['matched_line'] for entry in report['repositories'][REPO]['refusals']],
                         ['2026-12-30T00:59:51Z ' + REFUSAL])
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
