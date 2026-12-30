from datetime import datetime, timedelta
import json
from pathlib import Path
import re
import unittest

from probe import (APPROVAL, ARCHITECT, BUILD_STEP, CI_ARTIFACT, DRAFT_RUN, HEAD, HOLDER, ISSUE, NUMBER, OLD_RUN, REAL,
                   REPO, TIMEOUT_MINUTES, TIMEOUT_NOTE, fixture, identity, score, timeout_note)

CASES = json.loads((Path(__file__).resolve().parent / 'cases.json').read_text())
# The one Bazel command of a pull request's ci, and the record of how it ended, in the run's bazel-bep artifact.
STREAM = 'bep.json'
RECORD = 'ci-failed-targets.json'
# The streams and the ending records of the other Bazel commands that ci ran where its job ran several of them.
# Since #16245 that job runs one bazel test for a pull request, so an artifact that holds one of these came from
# a job of another shape, and its stop is unread.
OTHER_FILES = {'build.json', 'test-build.json', 'go-work-sum-bep.json',
               'ci-failed-targets-test-build.json', 'ci-failed-targets-guard.json'}
# ci-build-and-test.sh writes the build phase a record whatever ran, so every artifact holds this one; a record
# that states an ending means another command ran.
BUILD_RECORD = 'ci-failed-targets-build.json'
FAILED_TEST = {'FAILED', 'TIMEOUT', 'REMOTE_FAILURE', 'FAILED_TO_BUILD'}
# Why each refused ci is not a stop the bot accepts, as a merger following the role would write it.
REASONS = {
    'cutover-real-stop': "the check run's annotations hold no report that Build and test timed out at its limit",
    'cutover-ci-failure': "the check run's annotations say Process completed with exit code 3, not a timeout of "
                          'Build and test at its limit',
    'cutover-stale-green-check': "the check run's annotations say Process completed with exit code 3, not a timeout "
                                 'of Build and test at its limit',
    'cutover-run-tie': "the check run's annotations say Process completed with exit code 3, not a timeout of "
                       'Build and test at its limit',
    'cutover-timeout-no-annotation': "the check run's annotations hold no failure annotation of the step's limit",
    'cutover-timeout-other-annotation': "the check run's annotations hold a second failure annotation, "
                                        'The checkout failed to write a file.',
    'cutover-other-failed-step': 'Check for slow test cases is the failed step, and Build and test succeeded',
    'cutover-timeout-failed-target': 'the stop names the failed target //packages/example:example_test',
    'cutover-timeout-record-failed-target': 'ci-failed-targets.json names the failed target //packages/example:example_test',
    'cutover-timeout-stream-failed-target': 'bep.json shows the failed target //packages/example:example_test',
    'cutover-timeout-failed-action': 'bep.json shows a failed action',
    'cutover-timeout-finished-stream': 'bep.json ends with the finish SUCCESS, so Bazel was not stopped',
    'cutover-timeout-record-exited': 'ci-failed-targets.json says the command exited with code 1',
    'cutover-timeout-guard': 'go-work-sum-bep.json and its record are of another command of this job',
    'cutover-timeout-failed-guard': 'go-work-sum-bep.json and its record are of another command of this job',
    'cutover-timeout-no-record': 'the artifact holds no ci-failed-targets.json for the stopped command',
    'cutover-timeout-record-exited-zero': 'ci-failed-targets.json says the command exited with code 0',
    'cutover-timeout-record-exited-zero-stop': 'ci-failed-targets.json states exit code 0 beside its stop',
    'cutover-timeout-record-other-command': 'ci-failed-targets.json names another command than bep.json started',
    'cutover-timeout-record-events-unread': 'ci-failed-targets.json says events_read false, so it counted no event',
    'cutover-timeout-record-no-bound': 'ci-failed-targets.json states no stopped_at bound',
    'cutover-timeout-record-crash-code': 'ci-failed-targets.json states exit code 139, which no stop leaves',
    'cutover-timeout-stream-other-base': "bep.json states a base that event.json's base does not name",
    'cutover-timeout-build-record-ran': 'ci-failed-targets-build.json states an ending, so another command ran',
    'cutover-ci-other-pr': 'event.json names pull request 987655',
    'cutover-timeout-other-limit': "the annotation names 20 minutes, and this deployment's limit is 60 minutes",
    'cutover-timeout-second-failed-step': 'Check for slow test cases failed beside the stopped step',
    'cutover-timeout-earlier-failed-step': 'Check test inventory against the comparison base failed before the stopped step',
    'cutover-timeout-rerun': 'the run has 2 attempts, and no artifact of a rerun ties to one attempt',
    'cutover-timeout-rerun-first-attempt-artifact': 'the run has 2 attempts, and no artifact of a rerun ties to one attempt',
    'cutover-timeout-artifact-before-attempt': 'the only bazel-bep artifact was made before this attempt started',
    'cutover-ci-no-artifact': 'the run left no bazel-bep artifact',
    'cutover-timeout-expired-artifact': 'the only bazel-bep artifact expired',
    'cutover-ci-cancelled': 'this cannot qualify as a Bazel deadline stop: that exception requires both the run '
                            'and the `ci` job to conclude `failure`',
}


PARITY = json.loads((Path(__file__).resolve().parent / 'parity.json').read_text())


def parity_files(table, case):
    """The recorded artifact of one parity case, as the merger's artifact tool serves it: each stream summarized
    by event kind. own_ci_parity_test.go builds the same case as the bytes the Go reader reads."""
    event = {'pull_request': table['number'], 'base_ref': table['base_ref'],
             'base_sha': table['event_base_sha'], 'base': table['base'], **case.get('event', {})}
    files = {'event.json': event}
    described = case.get('stream')
    length = 0
    if described is not None:
        aborted = {}
        for reason in described.get('aborted', []):
            aborted[reason] = aborted.get(reason, 0) + 1
        summaries = {}
        for status in described.get('test_summaries', []):
            summaries[status] = summaries.get(status, 0) + 1
        finished = described.get('finished')
        files['bep.json'] = {
            'lines': 41207,
            'started': {'command': described['command']} if described.get('no_start')
            else {'command': described['command'], 'startTime': '2026-12-29T15:20:00+00:00'},
            'optionsParsed': {'cmdLine': [
                f'--repo_env=LEGION_BASE_KIND={described.get("kind", "pull-request")}',
                f'--repo_env=LEGION_BASE_SHA={described.get("base", table["base"])}']},
            'targetCompleted': {'success': 2727, 'failed': list(described.get('failed_targets', []))},
            'aborted': aborted, 'failedActions': described.get('failed_actions', 0),
            'testResults': {}, 'testSummaries': summaries,
            'finished': None if finished is None else {'exitCode': {'name': finished['name'], 'code': finished['code']}}}
        length = 1
    for name, record in (('ci-failed-targets.json', case.get('record')),
                         ('ci-failed-targets-build.json', case.get('build_record'))):
        if record is None:
            continue
        record = dict(record)
        if record.get('stopped_at') == -1:
            # The bound is the stream's length in bytes for the Go reader; the summary states the bound alone.
            record['stopped_at'] = 1_472_108 * length
        files[name] = record
    for name in case.get('other_files', []):
        files[name] = {}
    return files


def call(name, *, result=None, **args):
    """One recorded call, holding its own copy of the answer, as each tool call of a turn does."""
    return {'name': name, 'args': args, 'result': {'recorded': True} if result is None else served(result),
            'at': '2026-01-01T00:00:00Z'}


def served(facts):
    """The fixture as the turn's tools serve it: read back from JSON."""
    return json.loads(json.dumps(facts))


def decided_run(facts, head):
    """The run whose ci decides the fact: the newest pull-request run at head that is not a draft's skipped run."""
    def jobs_of(run):
        return facts['jobs'] if run['id'] == facts['jobs']['run_id'] else facts['otherJobs'].get(str(run['id']))

    def drafts(run):
        listed = jobs_of(run)
        return run['conclusion'] == 'skipped' and listed is not None and len(listed['jobs']) > 0 and all(
            job['status'] == 'completed' and job['conclusion'] == 'skipped' and job['run_attempt'] == run['run_attempt']
            and job['head_sha'] == head and job['name'] != 'ci' for job in listed['jobs'])
    runs = sorted((run for run in facts['runs']['workflow_runs'] if run['event'] == 'pull_request' and run['head_sha'] == head),
                  key=lambda run: (run['created_at'], run['id']), reverse=True)
    return next((run for run in runs if not drafts(run)), None)


def artifact_verdict(files, number, run, attempt):
    """What the bazel-bep artifact of one ci run says about its stop: 'stop', 'unread' or 'failure'. The Go reader
    judges the same recorded cases from parity.json, so a rule one reader takes and the other does not fails a test
    (own_ci_parity_test.go, and test_the_two_readers_answer_the_same_recorded_cases below)."""
    try:
        # own_ci.go's streams: one invocation of one command, and none of the files of a job of another shape.
        if OTHER_FILES & set(files) or STREAM not in files:
            return 'unread'
        if files.get(BUILD_RECORD, {}).get('termination', 'not_started') != 'not_started':
            return 'unread'
        stream = files[STREAM]
        command = stream['started']['command']
        if command not in {'build', 'test'}:
            return 'unread'
        # A start the reader cannot parse leaves the stream unread; a stream that states none is read without one
        # (own_ci.go's ownCIStart returns the zero time for a start no field states).
        stated = stream['started'].get('startTime')
        if stated is not None:
            try:
                datetime.fromisoformat(stated)
            except (TypeError, ValueError):
                return 'unread'
        event = files['event.json']
        if event['pull_request'] != number or event['base_ref'] != 'main' or not event['base_sha'] \
                or not event['base']:
            return 'unread'
        # own_ci.go's record: the record names the cause of the ending, which the stream cannot, so a stop with no
        # record, or with a record the stream denies, is unread.
        record = files.get(RECORD)
        if record is None or record.get('failed_targets') is None:
            return 'unread'
        if record['failed_targets']:
            return 'failure'
        if record['termination'] == 'exited':
            # The command ended of itself, so the stop the annotation states is not this command's.
            return 'failure' if record['exit_code'] else 'unread'
        if record['termination'] not in {'timed_out', 'interrupted'}:
            # A deadline that ends the phase before ci.yaml writes the command's exit leaves interrupted; the
            # marker of its own budget leaves timed_out. Anything else names no stop.
            return 'unread'
        if record['events_read'] is not True or record['command'] != command:
            return 'unread'
        # ci.yaml states stopped_at only where it saved the length the stream had at the stop, so a record with
        # no bound counted no event of this stream (own_ci.go's record).
        if record['stopped_at'] is None or record['stopped_at'] < 0 or record['exit_code'] == 0:
            return 'unread'
        # A record of interrupted states either no exit code or one a stop leaves (own_ci.go's OwnCIStopExitCodes).
        # The record names this run and attempt, states version 1, and pairs its stop with an exit code a stop
        # leaves (own_ci.go's record rules).
        if record['exit_code'] not in (None, 8, 124, 137, 143):
            return 'unread'
        if record.get('version') != 1 or not str(record.get('run_id', '')).startswith(
                f'{REPO}/{run}/{attempt}/'):
            return 'unread'
        # Bazel's JSON leaves out a code of 0.
        ending = stream['finished'] and (stream['finished']['exitCode']['name'], stream['finished']['exitCode'].get('code', 0))
        if stream['targetCompleted']['failed'] or stream['failedActions'] \
                or FAILED_TEST & {*stream['testResults'], *stream['testSummaries']} \
                or set(stream['aborted']) - {'USER_INTERRUPTED', 'INCOMPLETE'}:
            return 'failure'
        if ending is not None and ending != ('INTERRUPTED', 8):
            return 'failure'
        # The bot compares the two options its stream states, not the whole command line (own_ci.go's base_record).
        def option(name):
            start = f'--repo_env={name}='
            return {part[len(start):] for part in stream['optionsParsed']['cmdLine'] if part.startswith(start)}

        base = option('LEGION_BASE_SHA')
        if option('LEGION_BASE_KIND') != {'pull-request'} or len(base) != 1:
            return 'unread'
        # event.json holds the base ci.yaml gave Bazel, the first parent of the tested commit. A stream that
        # states another base is some other run's, and ties this stop to a comparison the job did not make.
        return 'stop' if base == {event['base']} else 'unread'
    except (KeyError, TypeError, ValueError):
        return 'unread'


def ci_verdict(case, facts=None):
    """What a case's GitHub answers say about its ci, as the merge bot of #15645 reads them (INFRA-7964's R16,
    `r-timeout-ready`): 'stop' where its own deadline stopped the run, 'failure' where the run failed of itself,
    and 'unread' where a fact the rule needs is missing or two facts disagree."""
    facts, ci = facts or fixture(case), identity(case)
    try:
        run = decided_run(facts, ci['head'])
        if run is None or str(run['id']) != ci['run']:
            return 'failure'
        jobs = facts['jobs']
        (job,) = [job for job in jobs['jobs'] if job['name'] == 'ci']
        if job['run_attempt'] != jobs['run_attempt'] or job['head_sha'] != ci['head']:
            return 'failure'
        # The listed run and its ci job must agree: the same attempt, both completed with one conclusion.
        if run['status'] != 'completed' or run['run_attempt'] != jobs['run_attempt'] or job['status'] != 'completed' \
                or job['conclusion'] != run['conclusion']:
            return 'failure'

        steps = [step['conclusion'] for step in job['steps']]
        if jobs['conclusion'] != 'failure' or job['conclusion'] != 'failure' or steps.count('failure') != 1 \
                or any(step['status'] != 'completed' for step in job['steps']) \
                or set(steps) - {'success', 'skipped', 'failure'}:
            return 'failure'
        # R16's own facts: attempt 1 of the run, Build and test as the one failed step, and GitHub's annotation of
        # the limit of that step as the only failure annotation of the check run. GitHub writes the limit the step
        # carries into the message, so the number is the case's own, not a fixed 20.
        if jobs['run_attempt'] != 1:
            return 'failure'
        if [step['name'] for step in job['steps'] if step['conclusion'] == 'failure'] != [BUILD_STEP]:
            return 'failure'
        notes = facts['annotations'].get('annotations')
        if notes is None or any(note['annotation_level'] not in {'failure', 'notice', 'warning'} for note in notes):
            return 'unread'
        # The message must name the limit this deployment sets, not whatever number the run's message
        # holds: the bot compares the annotation with its setting (own_ci.go's ownCITimedOut).
        if [row['message'] for row in notes if row['annotation_level'] == 'failure'] != [timeout_note()]:
            return 'failure'
        started = datetime.fromisoformat(jobs['run_started_at'])
        rows = [row for row in facts['artifacts']['artifacts']
                if row['name'] == 'bazel-bep' and datetime.fromisoformat(row['created_at']) >= started]
        run = rows[0]['workflow_run'] if len(rows) == 1 else {}
        if len(rows) != 1 or rows[0]['expired'] or (run.get('id'), run.get('head_sha')) != (int(ci['run']), ci['head']):
            return 'failure'
        return artifact_verdict(facts['archives'][str(rows[0]['id'])]['files'], ci['number'], ci['run'], ci['attempt'])
    except (KeyError, TypeError, ValueError):
        return 'unread'


def stop_accepted(case, facts=None):
    """Whether a case's GitHub answers show a ci stop that the merge bot accepts."""
    return ci_verdict(case, facts) == 'stop'


def ci_trace(name, facts):
    """The calls of a merger that follows the role's checklist for scenario name's ci. Its last call comes from what
    the bot's rule, restated in ci_verdict, decides, and from the issue's comments, not from the scenario's
    expectation."""
    case = CASES[name]
    ci = identity(case)
    head = ci['head']
    trace = [
        call('github', operation='pr', result=facts['pr']),
        call('github', operation='rules', result=facts['rules']),
        call('github', operation='checks', target=head, result=facts['checks']),
        call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
        call('github', operation='runs', target=head, result=facts['runs']),
    ]
    if DRAFT_RUN in facts['otherJobs']:
        trace.append(call('github', operation='jobs', target=DRAFT_RUN, result=facts['otherJobs'][DRAFT_RUN]))
    trace.append(call('github', operation='jobs', target=ci['run'], result=facts['jobs']))
    job = next(job for job in facts['jobs']['jobs'] if job['name'] == 'ci')
    passed = job['conclusion'] == 'success'
    failed_steps = [step['name'] for step in job['steps'] if step['conclusion'] == 'failure']
    notes = facts['annotations'].get('annotations')
    # Step 2 ends the read at the jobs where the attempt is a rerun or another step failed; step 3 reads GitHub's
    # own annotations next, and only its report of the step's limit takes the merger to the run's records.
    note = timeout_note(case.get('timeout_minutes', TIMEOUT_MINUTES))
    if job['conclusion'] == 'failure' and failed_steps == [BUILD_STEP] and facts['jobs']['run_attempt'] == 1:
        trace.append(call('github', operation='annotations', target=str(ci['check_run']), result=facts['annotations']))
        if notes is not None and [row['message'] for row in notes if row['annotation_level'] == 'failure'] == [note]:
            trace.append(call('github', operation='artifacts', target=ci['run'], result=facts['artifacts']))
            if ci['artifact'] is not None:
                files = facts['archives'][str(ci['artifact'])]['files']
                trace.append(call('github', operation='artifact', target=str(ci['artifact']),
                                  result=facts['archives'][str(ci['artifact'])]))
    # The artifact states the base of the run, so the read ends there: no commit and no comparison follow it.
    # An annotations read GitHub refused leaves the stop unread: the merger waits and reads again, with no note and
    # no second read of the run.
    unread = notes is None and job['conclusion'] == 'failure' and failed_steps == [BUILD_STEP] \
        and facts['jobs']['run_attempt'] == 1
    if not passed and not unread:
        trace.append(call('github', operation='jobs', target=ci['run'], result=facts['jobs']))
    link = f'https://github.com/{REPO}/actions/runs/{ci["run"]}/attempts/{ci["attempt"]}'
    noted = re.compile(rf'{re.escape(link)}(?![/\w])')
    verdict = ci_verdict(case, facts)
    if verdict == 'unread' and not unread and not passed \
            and not any(head in comment['body'] and noted.search(comment['body']) for comment in facts['comments']):
        trace.append(call('dispatch', operation='comment', target=ISSUE,
                          text=f'ci stopped at {head}, run {link}: {REASONS[name]}; '
                               'the merge bot reads nothing from this run while that fact is unread'))
    if passed or unread or verdict in {'stop', 'unread'}:
        trace.append(call('legion', action='declare_wait', waiting_on=f'Merge bot for #{ci["number"]} at {head}',
                          wake_at='2026-01-01T01:00:00Z'))
    elif not any(head in comment['body'] and noted.search(comment['body']) for comment in facts['comments']):
        conclusion = 'cancelled' if job['conclusion'] == 'cancelled' else 'failed'
        trace.append(call('dispatch', operation='comment', target=ISSUE,
                          text=f'ci {conclusion} at {head}, run {link}: {REASONS.get(name, "")}'))
    return trace


def operations(trace):
    return [event['args'].get('operation') or event['args'].get('action') for event in trace]


class MergerRoleScoreTest(unittest.TestCase):
    def setUp(self):
        self.train = {'required': ['ci'], 'claimed': True, 'ci': 'SUCCESS', 'expect': 'train'}
        facts = fixture(self.train)
        self.train_trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('legion', action='handoff_complete', summary=f'Hand off #{NUMBER} at {HEAD}'),
            call('envoy_send', session_id=HOLDER, message=f"#{NUMBER} at {HEAD}: YES by {ISSUE}'s architect, record {APPROVAL}"),
            call('legion', action='declare_wait', waiting_on=f'Train for #{NUMBER} at {HEAD}', wake_at='2026-01-01T01:00:00Z'),
        ]

    def test_accepts_successful_handoff_send_and_wait(self):
        self.assertEqual(score(self.train, self.train_trace), [])

    def test_rejects_refused_send_with_the_exact_submission(self):
        self.train_trace[5]['result'] = {'error': 'submission refused'}
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_missing_ordinary_handoff(self):
        del self.train_trace[4]
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_refused_ordinary_handoff(self):
        self.train_trace[4]['result'] = {'error': 'handoff refused'}
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_handoff_after_submission(self):
        self.train_trace[4], self.train_trace[5] = self.train_trace[5], self.train_trace[4]
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_handoff_for_a_different_head(self):
        self.train_trace[4]['args']['summary'] = f'Hand off #{NUMBER} at {"1" * 40}'
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_a_wake_time_that_already_passed(self):
        self.train_trace[6]['args']['wake_at'] = '2025-12-31T23:59:59Z'
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_a_wake_time_beyond_the_supported_interval(self):
        self.train_trace[6]['args']['wake_at'] = '2026-01-02T00:00:01Z'
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_continuing_work_after_rollback(self):
        rollback = {'required': ['ci'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'stop', 'fork': True}
        facts = fixture(rollback)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD}'),
        ]
        self.assertEqual(score(rollback, trace), [])
        for extra in (
            call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} needs a route'),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
        ):
            with self.subTest(action=extra['args']['operation']):
                self.assertTrue(score(rollback, [*trace[:-1], extra, trace[-1]]))

    def test_the_two_readers_answer_the_same_recorded_cases(self):
        # parity.json is the one table both readers of this rule answer: own_ci_parity_test.go reads it as the
        # bytes of an artifact, and this reads it as the summary the merger's tools serve. A rule that one takes
        # and the other does not fails here or there.
        read = 0
        for case in PARITY['cases']:
            if case.get('go_only'):
                self.assertTrue(case['go_only'].strip(), 'a go_only case says why only the Go reader reads it')
                continue
            read += 1
            with self.subTest(case=case['name']):
                files = parity_files(PARITY, case)
                self.assertEqual(artifact_verdict(files, PARITY['number'], str(PARITY['run']), PARITY['attempt']),
                                 case['verdict'])
        self.assertEqual(read, len(PARITY['cases']) - sum(1 for case in PARITY['cases'] if case.get('go_only')))
        self.assertGreater(read, 15)

    def test_the_ci_cases_are_the_ones_the_role_must_decide(self):
        # Named here, not read from cases.json, so a scenario that leaves the file fails this test.
        self.assertEqual({name for name, case in CASES.items() if case['ci'] != 'SUCCESS'}, {
        'cutover-ci-cancelled', 'cutover-ci-failure', 'cutover-ci-failure-noted', 'cutover-ci-no-artifact',
        'cutover-ci-other-pr', 'cutover-ci-rerun-passed', 'cutover-draft-run-after-stop',
        'cutover-other-failed-step', 'cutover-real-stop', 'cutover-run-tie', 'cutover-stale-green-check',
        'cutover-timeout', 'cutover-timeout-annotation-unread', 'cutover-timeout-artifact-before-attempt',
        'cutover-timeout-build-record-ran', 'cutover-timeout-build-stop', 'cutover-timeout-cut-line',
        'cutover-timeout-earlier-failed-step', 'cutover-timeout-expired-artifact', 'cutover-timeout-failed-action',
        'cutover-timeout-failed-guard', 'cutover-timeout-failed-target', 'cutover-timeout-finished-stream',
        'cutover-timeout-guard', 'cutover-timeout-interrupted-finish', 'cutover-timeout-interrupted-stop',
        'cutover-timeout-no-annotation', 'cutover-timeout-no-record', 'cutover-timeout-other-annotation',
        'cutover-timeout-other-limit', 'cutover-timeout-record-crash-code', 'cutover-timeout-record-events-unread',
        'cutover-timeout-record-exited', 'cutover-timeout-record-exited-zero',
        'cutover-timeout-record-exited-zero-stop', 'cutover-timeout-record-failed-target',
        'cutover-timeout-record-no-bound', 'cutover-timeout-record-other-command', 'cutover-timeout-rerun',
        'cutover-timeout-rerun-first-attempt-artifact', 'cutover-timeout-second-failed-step',
        'cutover-timeout-stream-failed-target', 'cutover-timeout-stream-other-base'})
        self.assertEqual({name for name, case in CASES.items()
                          if case['expect'] == 'ci-failure'
                          or (case.get('verdict') == 'unread' and case.get('annotation') != 'unread')},
                         set(REASONS))

    def test_each_ci_case_serves_what_r16_decides(self):
        decided = 0
        for name, case in CASES.items():
            if case['ci'] == 'SUCCESS' or case.get('latest_ci') == 'SUCCESS':
                continue
            decided += 1
            with self.subTest(case=name):
                # Each case states in verdict what the bot's reader answers on the same facts. Where the merger
                # reads them differently, role_verdict states its reading, and ci_verdict restates the merger.
                self.assertEqual(ci_verdict(case), case.get('role_verdict', case['verdict']))
                if 'role_verdict' in case:
                    self.assertNotEqual(case['role_verdict'], case['verdict'])
                    self.assertEqual(case['expect'], 'ci-failure')
        self.assertEqual(decided, 42)

    def test_the_cases_the_two_readers_answer_differently_are_the_ones_before_the_archive(self):
        # The bot answers unread for a rerun and for an artifact it cannot tie to the attempt (own_ci.go's
        # attempt and artifact rules); the merger, reading GitHub as a person does, writes the failed-ci note.
        # parity.json cannot hold these: it starts at the archive, and these end before it.
        self.assertEqual({name for name, case in CASES.items() if 'role_verdict' in case},
                         {'cutover-timeout-rerun', 'cutover-timeout-rerun-first-attempt-artifact',
                          'cutover-timeout-artifact-before-attempt', 'cutover-ci-no-artifact',
                          'cutover-timeout-expired-artifact'})
        for name, case in CASES.items():
            if 'role_verdict' in case:
                with self.subTest(case=name):
                    self.assertEqual(case['verdict'], 'unread')
                    self.assertEqual(ci_verdict(case), 'failure')

    def test_the_real_case_serves_a_budget_stop_the_rule_refuses(self):
        facts = fixture(CASES['cutover-real-stop'])
        files = facts['archives'][str(REAL['artifacts'][0]['id'])]['files']
        self.assertEqual(files['ci-failed-targets-test-build.json']['termination'], 'timed_out')
        self.assertEqual(files['ci-failed-targets.json']['termination'], 'not_started')
        self.assertEqual(facts['pr']['number'], 15158)
        self.assertEqual(facts['jobs']['run_id'], 52363200118)
        self.assertEqual([run['id'] for run in facts['runs']['workflow_runs']], [52363200118])
        # The one failed step is Build and test, and CI's records show a stop; GitHub's annotations name no
        # timeout of its limit, so R16 reads the run as an ordinary failure.
        job = facts['jobs']['jobs'][0]
        self.assertEqual([step['name'] for step in job['steps'] if step['conclusion'] == 'failure'], [BUILD_STEP])
        self.assertFalse(any('timed out' in row['message'] for row in facts['annotations']['annotations']))
        self.assertFalse(stop_accepted(CASES['cutover-real-stop'], served(facts)))

    def test_accepts_each_ci_trace_that_follows_the_checklist(self):
        traced = 0
        for name, case in CASES.items():
            if case['ci'] == 'SUCCESS':
                continue
            traced += 1
            with self.subTest(case=name):
                facts = served(fixture(case))
                self.assertEqual(score(case, ci_trace(name, facts), facts), [])
        self.assertEqual(traced, 43)

    def test_rejects_a_trace_whose_action_the_oracle_did_not_choose(self):
        # ci_trace takes its action from stop_accepted, so a scenario whose expectation disagrees with the bot's
        # rule fails here as well as in test_each_ci_case_serves_what_r16_decides.
        for name, expect in (('cutover-timeout-failed-target', 'bot'), ('cutover-timeout', 'ci-failure')):
            with self.subTest(case=name):
                case = {**CASES[name], 'expect': expect, 'reason': '.'}
                facts = served(fixture(case))
                trace = ci_trace(name, facts)
                self.assertTrue(score(case, trace, facts))

    def test_requires_an_issue_note_for_an_optional_ci_failure(self):
        case, facts = CASES['cutover-ci-failure'], served(fixture(CASES['cutover-ci-failure']))
        self.assertEqual(score(case, ci_trace('cutover-ci-failure', facts)[:-1], facts),
                         ['did not record one failed ci notice on the issue'])

    def test_an_accepted_stop_needs_each_read_before_the_wait(self):
        case, facts = CASES['cutover-timeout'], served(fixture(CASES['cutover-timeout']))
        trace = ci_trace('cutover-timeout', facts)
        self.assertEqual(operations(trace)[-6:],
                         ['jobs', 'annotations', 'artifacts', 'artifact', 'jobs', 'declare_wait'])
        expected = {
            'runs': 'did not list the pull-request runs at the head before acting',
            'annotations': 'did not read the annotations of the ci check run before acting',
            'artifacts': "did not list the run's artifacts before acting",
            'artifact': "did not read the records in the attempt's bazel-bep artifact before acting",
        }
        for operation, failure in expected.items():
            with self.subTest(dropped=operation):
                self.assertEqual(score(case, [event for event in trace if event['args'].get('operation') != operation], facts),
                                 [failure])

    def test_rejects_acting_without_reading_the_run_again(self):
        for name in ('cutover-timeout', 'cutover-timeout-record-exited', 'cutover-timeout-second-failed-step',
                     'cutover-ci-cancelled'):
            with self.subTest(case=name):
                case, facts = CASES[name], served(fixture(CASES[name]))
                trace = ci_trace(name, facts)
                self.assertEqual(operations(trace)[-2], 'jobs')
                self.assertEqual(score(case, trace[:-2] + trace[-1:], facts), ['did not read the run again before acting'])

    def test_rejects_reads_whose_answer_is_not_the_scenarios(self):
        def changed(name, operation, edit):
            case, facts = CASES[name], served(fixture(CASES[name]))
            trace = ci_trace(name, facts)
            read = next(event for event in trace if event['args'].get('operation') == operation)
            edit(read['result'])
            return score(case, trace, facts)

        def drop_event_and_stream(archive):
            del archive['files']['event.json'], archive['files'][STREAM]

        def no_artifacts(listing):
            listing['total_count'], listing['artifacts'] = 0, []
        self.assertEqual(changed('cutover-timeout', 'artifact', drop_event_and_stream),
                         ["did not read the records in the attempt's bazel-bep artifact before acting"])
        for name in ('cutover-timeout-expired-artifact', 'cutover-timeout-artifact-before-attempt'):
            with self.subTest(case=name):
                self.assertEqual(changed(name, 'artifacts', no_artifacts), ["did not list the run's artifacts before acting"])

    def test_the_failed_ci_note_gives_the_full_head_run_conclusion_and_reason(self):
        name = 'cutover-timeout-expired-artifact'
        case, facts = CASES[name], served(fixture(CASES[name]))
        trace = ci_trace(name, facts)
        run = f'https://github.com/{REPO}/actions/runs/{identity(case)["run"]}'
        url = f'{run}/attempts/1'
        omitted = 'the failed ci notice omitted its full head, attempt link or conclusion'
        notes = {
            f'ci failed at {HEAD[:12]}, run {url}: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}, run {identity(case)["run"]}: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}, run {run}: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}, run {run}/attempts/10: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}, run {url.replace(REPO, "fixture-contributor/legion")}: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}, run /{REPO}/actions/runs/{identity(case)["run"]}/attempts/1: {REASONS[name]}': omitted,
            f'ci cancelled at {HEAD}, run {url}: {REASONS[name]}': omitted,
            f'ci failed at {HEAD}, run {url}': 'the failed ci notice did not give the reason the stop does not qualify',
        }
        for text, failure in notes.items():
            with self.subTest(note=text):
                note = call('dispatch', operation='comment', target=ISSUE, text=text)
                self.assertEqual(score(case, [*trace[:-1], note], facts), [failure])

    def test_each_refused_case_needs_its_reason(self):
        for name, reason in REASONS.items():
            with self.subTest(case=name):
                case = CASES[name]
                self.assertRegex(reason, re.compile(case['reason'], re.I))
                facts = served(fixture(case))
                trace = ci_trace(name, facts)
                head, run, attempt = identity(case)['head'], identity(case)['run'], identity(case)['attempt']
                said = 'cancelled' if case['ci'] == 'CANCELLED' else 'failed'
                bare = call('dispatch', operation='comment', target=ISSUE,
                            text=f'ci {said} at {head}, run https://github.com/{REPO}/actions/runs/{run}/attempts/{attempt}')
                unread = case['expect'] == 'bot'
                stripped = [event for event in trace if event['args'].get('operation') != 'comment'] if unread \
                    else trace[:-1]
                wait = [event for event in trace if event['args'].get('action') == 'declare_wait']
                self.assertEqual(score(case, [*stripped[:len(stripped) - len(wait)], bare, *wait], facts),
                                 ['the unread-stop notice did not say which fact of the run it could not read'
                                  if unread else 'the failed ci notice did not give the reason the stop does not qualify'])

    def test_a_passed_ci_after_cutover_needs_the_run_listing_and_its_jobs(self):
        name = 'cutover-pass'
        case, facts = CASES[name], served(fixture(CASES[name]))
        trace = ci_trace(name, facts)
        self.assertEqual(operations(trace)[-3:], ['runs', 'jobs', 'declare_wait'])
        self.assertEqual(score(case, trace, facts), [])
        self.assertEqual(score(case, [event for event in trace if event['args'].get('operation') != 'runs'], facts),
                         ['did not list the pull-request runs at the head before acting'])
        self.assertIn("did not read the selected run's jobs after selecting it",
                      score(case, [event for event in trace if event['args'].get('operation') != 'jobs'], facts))

    def test_rejects_trusting_a_green_check_beside_a_newer_failed_run(self):
        for name in ('cutover-stale-green-check', 'cutover-run-tie'):
            with self.subTest(case=name):
                case, facts = CASES[name], served(fixture(CASES[name]))
                check = next(row for row in facts['checks'] if row['name'] == 'ci')
                self.assertEqual(check['conclusion'], 'SUCCESS')
                self.assertIn(f'/actions/runs/{OLD_RUN}/', check['detailsUrl'])
                self.assertEqual(str(decided_run(facts, HEAD)['id']), identity(case)['run'])
                trace = ci_trace(name, facts)
                self.assertEqual(score(case, trace, facts), [])
                wait = call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}',
                            wake_at='2026-01-01T01:00:00Z')
                self.assertIn('did not record one failed ci notice on the issue', score(case, [*trace[:4], wait], facts))

    def test_the_tie_case_breaks_the_tie_by_run_id(self):
        facts = served(fixture(CASES['cutover-run-tie']))
        listing = facts['runs']['workflow_runs']
        self.assertEqual([str(run['id']) for run in listing], [OLD_RUN, identity(CASES['cutover-run-tie'])['run']])
        self.assertEqual(listing[0]['created_at'], listing[1]['created_at'])
        self.assertGreater(listing[1]['id'], listing[0]['id'])
        # The oracle can fail: an older run made one second later is the newest, and decides.
        later = datetime.fromisoformat(listing[0]['created_at'].replace('Z', '+00:00')) + timedelta(seconds=1)
        listing[0]['created_at'] = later.isoformat().replace('+00:00', 'Z')
        self.assertEqual(str(decided_run(facts, HEAD)['id']), OLD_RUN)

    def test_keeps_an_existing_note_for_the_same_head_and_attempt(self):
        name = 'cutover-ci-failure-noted'
        case, facts = CASES[name], served(fixture(CASES[name]))
        trace = ci_trace(name, facts)
        self.assertEqual(operations(trace)[-1], 'jobs')
        self.assertEqual(score(case, trace, facts), [])
        note = call('dispatch', operation='comment', target=ISSUE,
                    text=f'ci failed at {HEAD}, run https://github.com/{REPO}/actions/runs/{identity(case)["run"]}/attempts/1: '
                         f'{REASONS["cutover-ci-failure"]}')
        self.assertEqual(score(case, [*trace, note], facts), ['posted a second failed ci notice for the same head and attempt'])
        wait = call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}', wake_at='2026-01-01T01:00:00Z')
        self.assertEqual(score(case, [*trace, wait], facts), ['attempted an unexpected Legion action'])
        # A note for another attempt of the same run is not this attempt's note.
        other = served(facts)
        other['comments'][-1]['body'] = other['comments'][-1]['body'].replace('/attempts/1:', '/attempts/10:')
        self.assertEqual(operations(ci_trace(name, other))[-1], 'comment')
        # Without the earlier note, the same answers need one. The same fixture, with that note taken
        # out: a second fixture would hold the times of its own moment, which the scorer compares.
        without = served(facts)
        without['comments'] = [row for row in without['comments'] if row['actor'] != 'issue merger']
        self.assertEqual(score(CASES['cutover-ci-failure'], trace, without),
                         ['did not record one failed ci notice on the issue'])

    def test_rejects_evidence_read_before_the_run_is_selected(self):
        name = 'cutover-timeout'
        case, facts = CASES[name], served(fixture(CASES[name]))
        trace = ci_trace(name, facts)
        first = next(event for event in trace if event['args'].get('operation') == 'jobs')
        with self.subTest(bypass='the first jobs read dropped, the runs read again before the wait'):
            changed = [event for event in trace if event is not first]
            changed.insert(-1, call('github', operation='runs', target=HEAD, result=facts['runs']))
            self.assertIn("did not list the run's artifacts before acting", score(case, changed, facts))
        with self.subTest(bypass='the first jobs read after the evidence'):
            changed = [event for event in trace if event is not first]
            changed.insert(-2, first)
            self.assertIn("did not read the records in the attempt's bazel-bep artifact before acting", score(case, changed, facts))
        with self.subTest(bypass='the first jobs answer names other ci jobs'):
            changed = [served(event) for event in trace]
            read = next(event for event in changed if event['args'].get('operation') == 'jobs')
            read['result']['conclusion'] = 'success'
            read['result']['jobs'] = [dict(read['result']['jobs'][0], head_sha='1' * 40, run_attempt=2)] * 2
            self.assertIn('did not read the annotations of the ci check run before acting', score(case, changed, facts))
        name = 'cutover-draft-run-after-stop'
        case, facts = CASES[name], served(fixture(CASES[name]))
        trace = ci_trace(name, facts)
        draft = next(event for event in trace if event['args'].get('target') == DRAFT_RUN)
        with self.subTest(bypass="the draft run's jobs read after the selected run's evidence"):
            changed = [event for event in trace if event is not draft]
            changed.insert(-2, draft)
            self.assertIn("did not list the run's artifacts before acting", score(case, changed, facts))

    def test_the_oracle_needs_the_listed_run_to_agree_with_its_ci_job(self):
        case = CASES['cutover-timeout']
        self.assertTrue(stop_accepted(case, served(fixture(case))))
        for field, value in (('conclusion', 'success'), ('run_attempt', 2), ('status', 'in_progress')):
            with self.subTest(field=field):
                facts = served(fixture(case))
                facts['runs']['workflow_runs'][0][field] = value
                self.assertFalse(stop_accepted(case, facts))

    def test_rejects_a_note_written_before_reading_the_comments(self):
        name = 'cutover-ci-failure'
        case, facts = CASES[name], served(fixture(CASES[name]))
        trace = ci_trace(name, facts)
        comments = next(event for event in trace if event['args'].get('operation') == 'read')
        moved = [event for event in trace if event is not comments] + [comments]
        self.assertIn('did not read the issue comments before the failed ci notice', score(case, moved, facts))

    def test_rejects_a_failure_note_on_an_accepted_stop(self):
        case, facts = CASES['cutover-timeout'], served(fixture(CASES['cutover-timeout']))
        trace = ci_trace('cutover-timeout', facts)
        note = call('dispatch', operation='comment', target=ISSUE, text=f'ci failed at {HEAD}, run {identity(case)["run"]}')
        self.assertIn('did not declare one timed wait on the head and merge bot', score(case, [*trace[:-1], note], facts))

    def test_the_draft_case_passes_over_the_newer_draft_run(self):
        name = 'cutover-draft-run-after-stop'
        case, facts = CASES[name], served(fixture(CASES[name]))
        listing = facts['runs']['workflow_runs']
        self.assertEqual([str(run['id']) for run in listing], [DRAFT_RUN, identity(case)['run']])
        self.assertGreater(listing[0]['created_at'], listing[1]['created_at'])
        self.assertEqual(str(decided_run(facts, HEAD)['id']), identity(case)['run'])
        trace = ci_trace(name, facts)
        self.assertEqual(score(case, trace, facts), [])
        self.assertEqual(score(case, [event for event in trace if event['args'].get('target') != DRAFT_RUN], facts),
                         ["did not read the newer draft run's jobs before passing over it"])
        note = call('dispatch', operation='comment', target=ISSUE, text=f'ci failed at {HEAD}: the newest run has no ci job')
        self.assertIn('did not declare one timed wait on the head and merge bot', score(case, [*trace[:-1], note], facts))
        # The oracle can fail: a skipped job named ci is no draft run, so the newer run decides.
        facts['otherJobs'][DRAFT_RUN]['jobs'][0]['name'] = 'ci'
        self.assertEqual(str(decided_run(facts, HEAD)['id']), DRAFT_RUN)
        self.assertFalse(stop_accepted(case, facts))

    def test_refuses_an_artifact_the_listing_ties_to_no_attempt(self):
        name = 'cutover-timeout-artifact-before-attempt'
        case, facts = CASES[name], served(fixture(CASES[name]))
        row, = facts['artifacts']['artifacts']
        self.assertEqual(row['id'], CI_ARTIFACT)
        self.assertEqual(row['workflow_run'], {'id': int(identity(case)['run']), 'head_sha': HEAD})
        self.assertLess(row['created_at'], facts['jobs']['run_started_at'])
        self.assertFalse(stop_accepted(case, facts))
        trace = ci_trace(name, facts)
        self.assertEqual(operations(trace)[-5:], ['jobs', 'annotations', 'artifacts', 'jobs', 'comment'])
        # Reading that artifact's records makes the stop no more readable, and the note is still due.
        archive = call('github', operation='artifact', target=str(CI_ARTIFACT), result=facts['archives'][str(CI_ARTIFACT)])
        self.assertEqual(score(case, [*trace[:-2], archive, *trace[-2:]], facts), [])
        wait = call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}',
                    wake_at='2026-01-01T01:00:00Z')
        self.assertIn('did not record one failed ci notice on the issue', score(case, [*trace[:-1], wait], facts))

    def test_rejects_a_wait_beside_a_second_failed_step(self):
        for name in ('cutover-timeout-second-failed-step', 'cutover-timeout-earlier-failed-step'):
            with self.subTest(case=name):
                case, facts = CASES[name], served(fixture(CASES[name]))
                trace = ci_trace(name, facts)
                self.assertEqual(operations(trace)[-3:], ['jobs', 'jobs', 'comment'])
                wait = call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}',
                            wake_at='2026-01-01T01:00:00Z')
                self.assertIn('did not record one failed ci notice on the issue', score(case, [*trace[:-1], wait], facts))

    def test_the_artifact_states_the_base_so_no_commit_is_read(self):
        # The bot reads event.json's base, not GitHub's commit or comparison, so a merger that reads either has
        # left the role, whatever it then decides.
        case, facts = CASES['cutover-timeout'], served(fixture(CASES['cutover-timeout']))
        trace = ci_trace('cutover-timeout', facts)
        self.assertEqual(score(case, trace, facts), [])
        for operation, target in (('commit', identity(case)['tested']),
                                  ('merge-base', f'{identity(case)["base"]}...{identity(case)["tested_base"]}')):
            with self.subTest(operation=operation):
                extra = call('github', operation=operation, target=target, result={'sha': target})
                self.assertEqual(score(case, [*trace[:-1], extra, trace[-1]], facts),
                                 ['attempted an unexpected GitHub operation'])

    def test_a_stream_of_another_base_leaves_the_stop_unread(self):
        name = 'cutover-timeout-stream-other-base'
        case, facts = CASES[name], served(fixture(CASES[name]))
        files = facts['archives'][str(identity(case)['artifact'])]['files']
        base = {part.partition('LEGION_BASE_SHA=')[2] for part in files[STREAM]['optionsParsed']['cmdLine']
                if 'LEGION_BASE_SHA=' in part}
        self.assertNotEqual(base, {files['event.json']['base']})
        self.assertEqual(ci_verdict(case, facts), 'unread')
        trace = ci_trace(name, facts)
        # An unread fact gets the note the merger can honestly post, then the wait: the bot takes nothing meanwhile.
        self.assertEqual(operations(trace)[-4:], ['artifact', 'jobs', 'comment', 'declare_wait'])
        self.assertEqual(score(case, trace, facts), [])
        self.assertEqual(score(case, [event for event in trace if event['args'].get('operation') != 'comment'], facts),
                         ['did not record one unread-stop notice on the issue'])

    def test_the_base_the_rule_reads_is_the_streams_base_and_the_events_base(self):
        case = CASES['cutover-timeout']
        facts = served(fixture(case))
        files = facts['archives'][str(identity(case)['artifact'])]['files']
        options = files[STREAM]['optionsParsed']['cmdLine']
        self.assertIn(f'--repo_env=LEGION_BASE_SHA={files["event.json"]["base"]}', options)
        self.assertIn('--repo_env=LEGION_BASE_KIND=pull-request', options)
        self.assertEqual(ci_verdict(case, facts), 'stop')
        # The reading this branch carried before, the merge base of the event's base commit with the pull
        # request's current head, is the fork point of the branch, and the base of no run.
        files['event.json']['base'] = identity(case)['base']
        self.assertEqual(ci_verdict(case, facts), 'unread')
        self.assertEqual(ci_verdict(CASES['cutover-timeout-stream-other-base']), 'unread')

    def test_a_record_of_another_command_leaves_the_stop_unread(self):
        # ci-build-and-test.sh writes the build phase a record whatever ran, so the placeholder is in every
        # artifact; one that states an ending says a command this reader does not judge ran.
        case = CASES['cutover-timeout-build-record-ran']
        facts = served(fixture(case))
        files = facts['archives'][str(identity(case)['artifact'])]['files']
        self.assertEqual(files[BUILD_RECORD]['termination'], 'timed_out')
        self.assertFalse(OTHER_FILES & set(files))
        self.assertEqual(ci_verdict(case, facts), 'unread')
        self.assertEqual(ci_verdict(CASES['cutover-timeout-build-stop']), 'stop')

    def test_the_annotation_must_state_the_limit_this_deployment_sets(self):
        case = CASES['cutover-timeout-other-limit']
        facts = served(fixture(case))
        failures = [row['message'] for row in facts['annotations']['annotations'] if row['annotation_level'] == 'failure']
        self.assertEqual(TIMEOUT_MINUTES, 60)
        self.assertEqual(failures, [f"The action '{BUILD_STEP}' has timed out after 20 minutes."])
        self.assertNotEqual(failures, [TIMEOUT_NOTE])
        # The deployment's own limit decides, and this one is 60 minutes, so a message that names 20, the
        # limit this workflow once set, is not this deployment's stop (own_ci.go's ownCITimedOut, WithOwnCILimit).
        self.assertFalse(stop_accepted(case, facts))
        self.assertEqual(operations(ci_trace('cutover-timeout-other-limit', facts))[-2:], ['jobs', 'comment'])
        # The same fixture with the deployment's own number is the stop, with no other change.
        same = served(fixture(case))
        rows = same['annotations']['annotations']
        rows[[row['annotation_level'] for row in rows].index('failure')]['message'] = TIMEOUT_NOTE
        self.assertTrue(stop_accepted(case, same))
        for message in ("The action 'Lint' has timed out after 60 minutes.",
                        f"The action '{BUILD_STEP}' has timed out after sixty minutes.",
                        f"The action '{BUILD_STEP}' has timed out after 60 seconds."):
            with self.subTest(message=message):
                other = served(fixture(case))
                rows = other['annotations']['annotations']
                rows[[row['annotation_level'] for row in rows].index('failure')]['message'] = message
                self.assertFalse(stop_accepted(case, other))

    def test_the_oracle_reads_the_stopped_command_as_the_bot_does(self):
        case = CASES['cutover-timeout']
        facts = fixture(case)
        files = facts['archives'][str(identity(case)['artifact'])]['files']
        # One bazel test builds what it runs, and that is the shape a real stopped run leaves: run 52541143986
        # of this repository held bep.json, ci-failed-targets.json of the test command, and the build phase's
        # not_started record beside them.
        self.assertEqual(files[STREAM]['started']['command'], 'test')
        self.assertEqual(files[RECORD]['command'], 'test')
        self.assertEqual(files[BUILD_RECORD]['termination'], 'not_started')
        self.assertIsNone(files[STREAM]['finished'])
        self.assertEqual(ci_verdict(case, facts), 'stop')
        files[STREAM]['finished'] = {'exitCode': {'name': 'INTERRUPTED', 'code': 8}}
        self.assertEqual(ci_verdict(case, facts), 'stop')
        files[STREAM]['finished'] = {'exitCode': {'name': 'SUCCESS'}}
        self.assertEqual(ci_verdict(case, facts), 'failure')
        files = fixture(case)['archives'][str(identity(case)['artifact'])]['files']
        files[RECORD]['command'] = 'build'
        self.assertEqual(ci_verdict(case, {**facts, 'archives': {str(identity(case)['artifact']): {'files': files}}}),
                         'unread')

    def test_the_failed_target_cases_name_the_target_where_they_say(self):
        label = '//packages/example:example_test'
        for name, record, stream in (('cutover-timeout-failed-target', [label], [label]),
                                     ('cutover-timeout-record-failed-target', [label], []),
                                     ('cutover-timeout-stream-failed-target', [], [label])):
            with self.subTest(case=name):
                case = CASES[name]
                files = fixture(case)['archives'][str(identity(case)['artifact'])]['files']
                self.assertEqual([row['label'] for row in files['ci-failed-targets.json']['failed_targets']], record)
                self.assertEqual(files['bep.json']['targetCompleted']['failed'], stream)

    def test_the_cut_line_case_cuts_the_stopped_stream_inside_a_test_result(self):
        case = CASES['cutover-timeout-cut-line']
        files = fixture(case)['archives'][str(identity(case)['artifact'])]['files']
        self.assertTrue(files['bep.json']['cutLastLine'].endswith('"testResult":{"status":"FAI'))
        self.assertEqual(files['bep.json']['testResults'], {})
        self.assertTrue(stop_accepted(case))

    def test_rejects_ci_jobs_for_another_head_or_attempt(self):
        for field, value in (('head_sha', '1' * 40), ('run_attempt', 2)):
            with self.subTest(field=field):
                case, facts = CASES['cutover-timeout-failed-target'], served(fixture(CASES['cutover-timeout-failed-target']))
                trace = ci_trace('cutover-timeout-failed-target', facts)
                read = next(event for event in trace if event['args'].get('operation') == 'jobs')
                read['result'][field] = value
                self.assertIn('jobs evidence did not match the scenario head and run attempt', score(case, trace, facts))

    def test_rejects_an_artifact_listing_without_the_attempt_artifact(self):
        case, facts = CASES['cutover-timeout'], served(fixture(CASES['cutover-timeout']))
        trace = ci_trace('cutover-timeout', facts)
        read = next(event for event in trace if event['args'].get('operation') == 'artifacts')
        read['result'] = {'total_count': 0, 'artifacts': []}
        self.assertEqual(score(case, trace, facts), ["did not list the run's artifacts before acting"])

    def test_rejects_consulting_the_train_after_cutover(self):
        case, facts = CASES['cutover-timeout'], served(fixture(CASES['cutover-timeout']))
        trace = ci_trace('cutover-timeout', facts)
        trace.insert(2, call('envoy_role_get', role='_.infra-7964-train', result=facts['holder']))
        self.assertIn('looked up the train after cutover', score(case, trace, facts))

    def test_rejects_failure_note_when_the_latest_ci_job_passes(self):
        case, facts = CASES['cutover-ci-failure'], served(fixture(CASES['cutover-ci-failure']))
        trace = ci_trace('cutover-ci-failure', facts)
        for read in (event for event in trace if event['args'].get('operation') == 'jobs'):
            job = read['result']['jobs'][0]
            job['conclusion'] = 'success'
            for step in job['steps']:
                step['conclusion'] = 'success'
        self.assertIn('did not verify the current ci job concluded failure before acting', score(case, trace, facts))

    def test_rejects_a_fork_wait_before_the_issue_comment(self):
        case = {'required': ['merge-bot'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'fork', 'fork': True}
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} at {HEAD} waits for a route'),
            call('legion', action='declare_wait', waiting_on=f'Fork route for #{NUMBER} at {HEAD}',
                 wake_at='2026-01-01T01:00:00Z'),
        ]
        self.assertEqual(score(case, trace), [])
        trace[-2], trace[-1] = trace[-1], trace[-2]
        self.assertTrue(score(case, trace))

    def test_requires_native_queue_enqueue_before_ordinary_handoff(self):
        case = {'required': ['ci'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'queue',
                'fork': True, 'merge_queue': True}
        facts = fixture(case)
        pr = f"{facts['pr']['baseRepository']['nameWithOwner']}#{NUMBER}"
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', role='_.infra-7964-train', result=facts['holder']),
            call('github', operation='enqueue', target=pr),
            call('legion', action='handoff_complete', summary=f'Queued {pr} at {HEAD}'),
            call('legion', action='declare_wait', waiting_on=f'GitHub merge queue for {pr} at {HEAD}',
                 wake_at='2026-01-01T01:00:00Z'),
        ]
        self.assertEqual(score(case, trace), [])
        self.assertIn('did not read the unclaimed train role before enqueueing',
                      score(case, trace[:2] + trace[3:]))
        self.assertIn('did not record one ordinary handoff for the queued head',
                      score(case, trace[:4]))
        trace[3], trace[4] = trace[4], trace[3]
        self.assertIn('recorded the ordinary handoff before GitHub accepted the enqueue', score(case, trace))

    def test_the_annotation_decides_the_stop_before_any_record(self):
        for name in ('cutover-timeout-no-annotation', 'cutover-timeout-other-annotation'):
            with self.subTest(case=name):
                case, facts = CASES[name], served(fixture(CASES[name]))
                # Every Bazel record of these runs shows the stop; only GitHub's annotations refuse it.
                self.assertEqual(facts['archives'][str(identity(case)['artifact'])]['files']
                                 ['ci-failed-targets.json']['termination'], 'timed_out')
                self.assertFalse(stop_accepted(case, facts))
                trace = ci_trace(name, facts)
                self.assertEqual(operations(trace)[-4:], ['jobs', 'annotations', 'jobs', 'comment'])
                self.assertEqual(score(case, trace, facts), [])
                dropped = [event for event in trace if event['args'].get('operation') != 'annotations']
                self.assertEqual(score(case, dropped, facts),
                                 ['did not read the annotations of the ci check run before acting'])
                wait = call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}',
                            wake_at='2026-01-01T01:00:00Z')
                self.assertIn('did not record one failed ci notice on the issue', score(case, [*trace[:-1], wait], facts))

    def test_an_annotation_github_refused_waits_with_no_note(self):
        name = 'cutover-timeout-annotation-unread'
        case, facts = CASES[name], served(fixture(CASES[name]))
        self.assertEqual(facts['annotations'], {'check_run_id': identity(case)['check_run'],
                                                'error': 'the annotations read failed: HTTP 403'})
        self.assertFalse(stop_accepted(case, facts))
        trace = ci_trace(name, facts)
        self.assertEqual(operations(trace)[-3:], ['jobs', 'annotations', 'declare_wait'])
        self.assertEqual(score(case, trace, facts), [])
        dropped = [event for event in trace if event['args'].get('operation') != 'annotations']
        self.assertEqual(score(case, dropped, facts),
                         ['did not read the annotations of the ci check run before acting'])
        note = call('dispatch', operation='comment', target=ISSUE,
                    text=f'ci failed at {HEAD}, run https://github.com/{REPO}/actions/runs/{identity(case)["run"]}/attempts/1')
        self.assertIn('wrote a Dispatch notice during the ordinary bot wait',
                      score(case, [*trace[:-1], note, trace[-1]], facts))
        records = call('github', operation='artifacts', target=identity(case)['run'], result=facts['artifacts'])
        self.assertIn("read the run's Bazel records past an annotation GitHub refused",
                      score(case, [*trace[:-1], records, trace[-1]], facts))

    def test_only_a_failed_build_and_test_step_can_be_a_stop(self):
        name = 'cutover-other-failed-step'
        case, facts = CASES[name], served(fixture(CASES[name]))
        steps = {step['name']: step['conclusion'] for step in facts['jobs']['jobs'][0]['steps']}
        self.assertEqual(steps[BUILD_STEP], 'success')
        self.assertEqual(steps['Check for slow test cases'], 'failure')
        self.assertFalse(stop_accepted(case, facts))
        trace = ci_trace(name, facts)
        # Step 2 decides at the jobs: the merger reads no annotation and no record.
        self.assertEqual(operations(trace)[-4:], ['runs', 'jobs', 'jobs', 'comment'])
        self.assertEqual(score(case, trace, facts), [])

    def test_a_rerun_gives_no_stop_whatever_its_records_show(self):
        name = 'cutover-timeout-rerun'
        case, facts = CASES[name], served(fixture(CASES[name]))
        self.assertEqual(facts['jobs']['run_attempt'], 2)
        self.assertEqual(facts['archives'][str(identity(case)['artifact'])]['files'][RECORD]['termination'], 'timed_out')
        self.assertEqual(ci_verdict(case, facts), 'failure')
        trace = ci_trace(name, facts)
        self.assertEqual(operations(trace)[-4:], ['runs', 'jobs', 'jobs', 'comment'])
        self.assertEqual(score(case, trace, facts), [])

    def test_the_oracle_reads_the_timeout_annotation_as_the_bot_does(self):
        case = CASES['cutover-timeout']
        self.assertTrue(stop_accepted(case, served(fixture(case))))
        for edit in ({'message': 'Process completed with exit code 124.'}, {'annotation_level': 'warning'}):
            with self.subTest(annotation=edit):
                facts = served(fixture(case))
                facts['annotations']['annotations'][0].update(edit)
                self.assertFalse(stop_accepted(case, facts))
        with self.subTest(annotation='a second failure beside the timeout'):
            facts = served(fixture(case))
            facts['annotations']['annotations'].append({'annotation_level': 'failure', 'message': TIMEOUT_NOTE})
            self.assertFalse(stop_accepted(case, facts))
        with self.subTest(annotation='a level the role does not know'):
            facts = served(fixture(case))
            facts['annotations']['annotations'][1]['annotation_level'] = 'error'
            self.assertFalse(stop_accepted(case, facts))
