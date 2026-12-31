"""The collector's reads again of a final pass while the workflow projection is behind, in a module of their own so
each test target stays inside 60 s."""
import contextlib
import datetime as dt
import io
import json
import os
import subprocess
import sys
import unittest
from unittest import mock

from test_collector import HERE, REPO, CollectorCase


class ProjectionWaitTest(CollectorCase):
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


if __name__ == '__main__':
    unittest.main()
