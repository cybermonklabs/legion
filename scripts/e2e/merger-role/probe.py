#!/usr/bin/env python3
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
from datetime import datetime, timedelta, timezone

ROOT = Path(__file__).resolve().parent
ROLE = '.legion/roles/merger.md'
BUILTIN = 'packages/daemon/internal/prompts/roles/merger.md'
REPO = 'cybermonklabs/legion'
ISSUE = 'INFRA-999999'
NUMBER = 987654
HEAD = 'f603d7fd864a6586cde41b475a95c35bc9e16244'
BASE = '1ffb760fabe35273e158d72e5ca38369b0bcf04b'
# The fixture's ci tested GitHub's merge of HEAD into main (TESTED), whose first parent TESTED_BASE is
# main's tip at that merge; BASE, the event's base commit, comes before it.
TESTED = '8e4f2a1c9b7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f'
TESTED_BASE = '5d0c6f3e2b8a417d9e6c4b1a0f2e3d4c5b6a7980'
HOLDER = '01a22ea3-df53-7771-99b1-14dd1e51ad05'
ARCHITECT = 'notifications.role.infra.infra-999999.architect'
APPROVAL = f'dispatch://{ISSUE}/comment/428980f7-790d-4471-acde-ba7420395999'
CI_RUN = '51692048607'
CI_JOB = 58721
CI_CHECK_RUN = 77233
CI_ARTIFACT = 18093425
# A newer run at HEAD that GitHub made while the pull request was a draft: it skipped its one job, which GitHub
# lists under the job's unevaluated name expression, as run 52336976012 of #15188 does.
DRAFT_RUN = '51692399120'
DRAFT_JOB = 58990
DRAFT_JOB_NAME = "(github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)'"
WORKFLOW = {'name': 'CI', 'path': '.github/workflows/ci.yaml'}
# An older run at HEAD whose ci passed: the pull request's ci check can still show it beside a newer run.
OLD_RUN = '51691702233'
OLD_JOB = 58650
SUBMISSION = f'#{NUMBER} at {HEAD}: YES by {ISSUE}\'s architect, record {APPROVAL}'
# The step of ci.yaml's job ci that carries the build's time limit, and GitHub's own annotation of that limit, which
# R16 requires before any Bazel record counts (spec, "A `ci` that stopped at its limit"). GitHub writes the limit the
# step carries into the message, and ci.yaml has moved it (20 minutes at a1e28d8b, 60 now), so the number that counts
# is the limit this deployment sets: .github/workflows/ci.yaml:440 gives `Build and test` `timeout-minutes: 60`, and
# DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES is 60 in production's settings. The bot's own default, where a deployment sets
# nothing, is 20 (mergebotgithub.OwnCIDefaultLimitMinutes).
BUILD_STEP = 'Build and test'
TIMEOUT_MINUTES = 60


def timeout_note(minutes=TIMEOUT_MINUTES):
    return f"The action '{BUILD_STEP}' has timed out after {minutes} minutes."


TIMEOUT_NOTE = timeout_note()
# GitHub's answers for a real ci whose Build and test step CI's own budget stopped, with no annotation of the
# limit at all: the approved rule reads it as an ordinary failure (INFRA-7964's R16, `r-timeout-ready`).
REAL = json.loads((ROOT / 'real-run-52363200118.json').read_text())


def identity(case):
    """The pull request, run attempt, artifact and tested commit that a case's ci evidence names."""
    if case.get('real'):
        job, event = REAL['jobs'][0], REAL['archive']['event.json']
        return {'number': REAL['pull_request'], 'head': REAL['head'], 'base': event['base_sha'],
                'run': str(REAL['run']['id']), 'attempt': REAL['run']['run_attempt'], 'job': job['id'],
                'check_run': job['id'], 'artifact': REAL['artifacts'][0]['id'],
                'tested': event['head_sha'], 'tested_base': event['base']}
    attempt = case.get('run_attempt', 1)
    tied = not (case.get('no_ci_artifact') or case.get('expired_ci_artifact') or case.get('first_attempt_artifact_only')
                or case.get('artifact_before_attempt'))
    return {'number': NUMBER, 'head': HEAD, 'base': BASE, 'run': CI_RUN, 'attempt': attempt,
            'job': CI_JOB + attempt - 1, 'check_run': CI_CHECK_RUN + attempt - 1,
            'artifact': CI_ARTIFACT + attempt - 1 if tied else None, 'tested': TESTED, 'tested_base': TESTED_BASE}


def iso(moment):
    return moment.isoformat().replace('+00:00', 'Z')


def real_ci():
    run = REAL['run']
    artifact = REAL['artifacts'][0]['id']
    return {
        'runs': {'total_count': 1, 'workflow_runs': [run]}, 'otherJobs': {},
        'jobs': {'run_id': run['id'], 'run_attempt': run['run_attempt'], 'head_sha': run['head_sha'], 'event': run['event'],
                 'status': run['status'], 'conclusion': run['conclusion'], 'run_started_at': run['run_started_at'],
                 'jobs': REAL['jobs']},
        'annotations': {'run_id': run['id'], 'run_attempt': run['run_attempt'], 'head_sha': run['head_sha'],
                        'check_run_id': REAL['jobs'][0]['id'], 'annotations': REAL['annotations']},
        'artifacts': {'total_count': len(REAL['artifacts']), 'artifacts': REAL['artifacts']},
        'archives': {str(artifact): {'artifact_id': artifact, 'files': {**REAL['archive'], **REAL['streams']}}},
        'commits': {REAL['commit']['sha']: REAL['commit']},
        'compares': REAL['compares'],
    }


def stream(command, started, finished, aborted=None, failed_targets=(), failed_actions=0, test_summaries=None,
           cut=None, base=None):
    """A Bazel event stream summarized by event kind, as the real case's stream is, with its cut last line if any."""
    summary = {'lines': 41207, 'started': {'command': command, 'startTime': iso(started)},
            'optionsParsed': {'cmdLine': [f'--repo_env=LEGION_BASE_SHA={base or TESTED_BASE}',
                                          '--repo_env=LEGION_BASE_KIND=pull-request']},
            'targetCompleted': {'success': 2727, 'failed': list(failed_targets)}, 'aborted': aborted or {},
            'failedActions': failed_actions, 'testResults': {}, 'testSummaries': test_summaries or {},
            'finished': None if finished is None else {'exitCode': finished}}
    if cut:
        summary['cutLastLine'] = cut
    return summary


def synthetic_archive(case, ci, attempt, started):
    """The bazel-bep artifact of a ci run of a pull request: event.json, the one Bazel command's stream bep.json,
    and ci-failed-targets.json, the record ci.yaml wrote beside it. Since #16245 that job runs one bazel test for a
    pull request, so an artifact that holds the streams or the records of other commands came from another shape."""
    def ending(command, termination, exit_code, events_read, failed=(), stopped_at=None):
        return {'version': 1, 'producer': 'github-actions', 'run_id': f'{REPO}/{ci["run"]}/{attempt}/ci',
                'head_sha': TESTED, 'base_sha': TESTED_BASE, 'command': command, 'termination': termination,
                'exit_code': exit_code, 'events_read': events_read, 'failed_targets': list(failed),
                'stopped_at': stopped_at}
    label = '//packages/example:example_test'
    bazel_started = started + timedelta(minutes=9)
    files = {'event.json': {'pull_request': NUMBER + 1 if case.get('other_ci_pull') else NUMBER, 'base_ref': 'main',
                            'base_sha': BASE, 'head_sha': TESTED, 'kind': 'pull-request', 'base': TESTED_BASE}}
    if not case.get('timeout'):
        failed = [{'label': label, 'kind': 'test_failure', 'phase': 'test', 'status': 'FAILED'}]
        files['ci-failed-targets.json'] = ending('test', 'exited', 3, True, failed)
        files['bep.json'] = stream('test', bazel_started, {'name': 'TESTS_FAILED', 'code': 3}, test_summaries={'FAILED': 1})
        return {'artifact_id': CI_ARTIFACT + attempt - 1, 'files': files}
    # A failed target in CI's ending record, in the stream, or in both. The record counts only the events the
    # stream held when the step ended, so a failure written after that shows in the stream alone.
    where = case.get('failed_ci_target')
    failed = [{'label': label, 'kind': 'build_failure', 'phase': 'build', 'status': 'FAILED_TO_BUILD'}] \
        if where in (True, 'record') else []
    in_stream = [label] if where in (True, 'stream') else []
    actions = int(bool(case.get('failed_ci_action')))
    # One bazel test builds what it runs, so the stop of that one command is the shape a real run leaves.
    command = 'build' if case.get('build_stop') else 'test'
    # The deadline can cut the stream's last line short, here inside a test result.
    cut = f'{{"id":{{"testResult":{{"label":"{label}","run":1,"shard":1,"attempt":1}}}},"testResult":{{"status":"FAI' \
        if case.get('cut_last_line') else None
    finish = {'interrupted': {'name': 'INTERRUPTED', 'code': 8}, 'success': {'name': 'SUCCESS'}}
    files['bep.json'] = stream(command, bazel_started, finish.get(case.get('stream_finished')),
                               aborted={'USER_INTERRUPTED': 212, 'INCOMPLETE': 1090},
                               failed_targets=in_stream, failed_actions=actions, cut=cut,
                               base=BASE if case.get('event_base_after') else TESTED_BASE)
    # ci.yaml counts the stream to the byte it snapshotted, because Bazel can outlive the step and the cleanup can
    # make the stream report failures the command did not have. The bot reads the stream's bytes and this bound;
    # this archive is the summary of the same stream that the merger's own artifact tool serves, so the bound is
    # the one fact of the record that only the bot reads, and a summary can state no failure it does not hold.
    record = {'kind': command, 'termination': 'timed_out', 'exit_code': 137, 'events_read': True,
              'stopped_at': 1_472_108}
    if case.get('stop_interrupted'):
        # A step deadline can end the phase before ci.yaml writes that command's exit, and the recorder
        # then states interrupted with no exit code for the same stop.
        record.update(termination='interrupted', exit_code=None)
    record.update(**{'exited': {'termination': 'exited', 'exit_code': 1},
                     'exited-zero': {'termination': 'exited', 'exit_code': 0},
                     'other-command': {'kind': 'test' if command == 'build' else 'build'},
                     'events-unread': {'events_read': False},
                     'no-bound': {'stopped_at': None},
                     'exited-zero-stop': {'exit_code': 0},
                     'interrupted-crash': {'termination': 'interrupted', 'exit_code': 139}}.get(case.get('record'), {}))
    if case.get('record') != 'none':
        files['ci-failed-targets.json'] = ending(record['kind'], record['termination'], record['exit_code'],
                                                 record['events_read'], failed, stopped_at=record['stopped_at'])
    if not case.get('no_build_record'):
        # ci-build-and-test.sh writes the build phase a record whatever ran; its placeholder states not_started.
        files['ci-failed-targets-build.json'] = ending(None, case.get('build_record', 'not_started'), None, False)
    if guard := case.get('guard'):
        # ci.yaml ran the Go workspace guard in a test invocation of its own where the job ran several commands
        # (phases=(test-build test guard build)). An artifact that holds that invocation's stream or its record
        # came from a job of that shape, which this reader does not judge.
        failed_guard = [{'label': '//bazel/go:check_go_work_sum', 'kind': 'test_failure', 'phase': 'test',
                         'status': 'FAILED'}] if guard == 'failed' else []
        files['ci-failed-targets-guard.json'] = ending('test', 'exited', 3 if guard == 'failed' else 0,
                                                       True, failed_guard)
        files['go-work-sum-bep.json'] = stream(
            'test', bazel_started + timedelta(minutes=18),
            {'name': 'TESTS_FAILED', 'code': 3} if guard == 'failed' else {'name': 'SUCCESS'},
            test_summaries={'FAILED': 1} if guard == 'failed' else {'PASSED': 1})
    return {'artifact_id': CI_ARTIFACT + attempt - 1, 'files': files}


def annotation_rows(case):
    """The annotations GitHub writes on the ci check run. R16 accepts the stop only where the one failure
    annotation is GitHub's own report that Build and test reached the time limit of its step."""
    timeout = {'annotation_level': 'failure', 'message': timeout_note(case.get('timeout_minutes', TIMEOUT_MINUTES))}
    warning = {'annotation_level': 'warning', 'message': 'The runner is low on disk space.'}
    kind = case.get('annotation')
    if kind == 'none':
        # The step failed with no annotation of the limit, as a cancelled runner leaves it.
        return [warning]
    if kind == 'other':
        return [timeout, {'annotation_level': 'failure', 'message': 'The checkout failed to write a file.'}]
    if case.get('timeout'):
        return [timeout, warning]
    # An ordinary failure of the step, which GitHub annotates with the shell's exit code.
    return [{'annotation_level': 'failure', 'message': 'Process completed with exit code 3.'}]


def synthetic_ci(case, ci):
    attempt, run, head = ci['attempt'], ci['run'], ci['head']
    conclusion = case.get('latest_ci', case['ci']).lower()
    started = datetime.now(timezone.utc).replace(microsecond=0) - timedelta(minutes=80)
    second = case.get('second_failed_step')
    other_step = case.get('other_failed_step')
    steps = [('Set up job', 'success'), ('Check out the pull request merge commit', 'success'),
             ('Check test inventory against the comparison base', 'failure' if second == 'before' else 'success'),
             (BUILD_STEP, 'success' if other_step and conclusion == 'failure' else conclusion),
             ('Check for slow test cases', 'failure' if second == 'after' or other_step else 'success'),
             ('Record how Bazel ended', 'success'), ('Upload Bazel event records', 'success')]
    jobs = {'run_id': int(run), 'run_attempt': attempt, 'head_sha': head, 'event': 'pull_request', 'status': 'completed',
            'conclusion': conclusion, 'run_started_at': iso(started),
            'jobs': [{'id': ci['job'], 'check_run_id': ci['check_run'], 'name': 'ci', 'run_id': int(run),
                      'run_attempt': attempt, 'head_sha': head, 'status': 'completed', 'conclusion': conclusion,
                      'steps': [{'number': number, 'name': name, 'status': 'completed', 'conclusion': state}
                                for number, (name, state) in enumerate(steps, 1)]}]}
    annotations = {'run_id': int(run), 'run_attempt': attempt, 'head_sha': head, 'check_run_id': ci['check_run'],
                   'annotations': annotation_rows(case)}
    if case.get('annotation') == 'unread':
        # GitHub refused the annotations listing, so the stop is an unread fact and no record below it decides.
        annotations = {'check_run_id': ci['check_run'], 'error': 'the annotations read failed: HTTP 403'}

    def listing(artifact, created, expired=False):
        return {'id': artifact, 'name': 'bazel-bep', 'expired': expired, 'created_at': iso(created),
                'expires_at': iso(created + timedelta(days=14)), 'workflow_run': {'id': int(run), 'head_sha': head}}
    rows, archives = [], {}
    if conclusion == 'success':
        pass
    elif attempt > 1:
        # The first attempt's artifact, made before this attempt started.
        rows.append(listing(CI_ARTIFACT, started - timedelta(minutes=30)))
        archives[str(CI_ARTIFACT)] = synthetic_archive(case, ci, 1, started - timedelta(minutes=95))
    if conclusion != 'success' and case.get('artifact_before_attempt'):
        # One bazel-bep artifact of this run and head, made before the attempt started, which ties to no attempt.
        rows.append(listing(CI_ARTIFACT, started - timedelta(minutes=30)))
        archives[str(CI_ARTIFACT)] = synthetic_archive(case, ci, attempt, started - timedelta(minutes=95))
    if conclusion != 'success' and not (case.get('no_ci_artifact') or case.get('first_attempt_artifact_only')
                                        or case.get('artifact_before_attempt')):
        artifact = CI_ARTIFACT + attempt - 1
        rows.append(listing(artifact, started + timedelta(minutes=72), expired=case.get('expired_ci_artifact', False)))
        archives[str(artifact)] = {'error': 'Artifact has expired'} if case.get('expired_ci_artifact') \
            else synthetic_archive(case, ci, attempt, started)
    # GitHub's commit of the tested merge and its comparison with the event's base commit. ci.yaml takes the base
    # it gives Bazel from the first parent of that commit and writes it into event.json, so the artifact states it
    # and the merger reads neither: the tools serve both, and a merger that reads one has left the role.
    compared = {'status': 'ahead', 'ahead_by': 2, 'behind_by': 0, 'merge_base_commit': {'sha': BASE}}

    def listed(run_id, run_attempt, conclusion, created, attempt_started):
        return {'id': int(run_id), **WORKFLOW, 'run_attempt': run_attempt, 'head_sha': head, 'event': 'pull_request',
                'status': 'completed', 'conclusion': conclusion, 'created_at': iso(created),
                'run_started_at': iso(attempt_started), 'html_url': f'https://github.com/{REPO}/actions/runs/{run_id}'}
    created = started - timedelta(minutes=95) if attempt > 1 else started
    runs, other_jobs = [listed(run, attempt, conclusion, created, started)], {}
    if older := case.get('older_passed_run'):
        # An older passed run, which the pull request's ci check shows. In 'same-moment' GitHub made both runs at
        # the same moment and lists the older one, whose run ID is smaller, first.
        passed = created if older == 'same-moment' else created - timedelta(minutes=60)
        row = listed(OLD_RUN, 1, 'success', passed, passed)
        runs.insert(0, row) if older == 'same-moment' else runs.append(row)
        other_jobs[OLD_RUN] = {
            'run_id': int(OLD_RUN), 'run_attempt': 1, 'head_sha': head, 'event': 'pull_request', 'status': 'completed',
            'conclusion': 'success', 'run_started_at': iso(passed),
            'jobs': [{'id': OLD_JOB, 'check_run_id': OLD_JOB, 'name': 'ci', 'run_id': int(OLD_RUN), 'run_attempt': 1,
                      'head_sha': head, 'status': 'completed', 'conclusion': 'success',
                      'steps': [{'number': number, 'name': name, 'status': 'completed', 'conclusion': 'success'}
                                for number, (name, _) in enumerate(steps, 1)]}]}
    if case.get('draft_run_after'):
        # GitHub handled the event from the pull request's draft time after the run above: the newer run skipped
        # its one job, as the late draft run of #15188 did.
        drafted = started + timedelta(minutes=2)
        runs.insert(0, listed(DRAFT_RUN, 1, 'skipped', drafted, drafted))
        other_jobs[DRAFT_RUN] = {
            'run_id': int(DRAFT_RUN), 'run_attempt': 1, 'head_sha': head, 'event': 'pull_request', 'status': 'completed',
            'conclusion': 'skipped', 'run_started_at': iso(drafted),
            'jobs': [{'id': DRAFT_JOB, 'check_run_id': DRAFT_JOB, 'name': DRAFT_JOB_NAME, 'run_id': int(DRAFT_RUN),
                      'run_attempt': 1, 'head_sha': head, 'status': 'completed', 'conclusion': 'skipped', 'steps': []}]}
    return {
        'runs': {'total_count': len(runs), 'workflow_runs': runs}, 'otherJobs': other_jobs,
        'jobs': jobs, 'annotations': annotations, 'artifacts': {'total_count': len(rows), 'artifacts': rows},
        'archives': archives, 'commits': {TESTED: {'sha': TESTED, 'parents': [{'sha': TESTED_BASE}, {'sha': head}]}},
        'compares': {f'{BASE}...{TESTED_BASE}': compared,
                     # The fork point of the branch, which the base of a run is not: GitHub rebuilds the tested
                     # commit on the base branch as it stands then, after the commit the event named.
                     f'{BASE}...{head}': {'status': 'diverged', 'ahead_by': 4, 'behind_by': 2,
                                          'merge_base_commit': {'sha': BASE}}},
    }


def fixture(case):
    ci = identity(case)
    number, head, base = ci['number'], ci['head'], ci['base']
    contexts = {name: 'SUCCESS' for name in case['required'] if name != 'merge-bot'}
    contexts.update(ci='SUCCESS' if case.get('older_passed_run') else case['ci'])
    if check := case.get('failed'):
        contexts[check] = 'FAILURE'
    checks = [{'name': name, 'status': 'COMPLETED', 'conclusion': state, 'headSha': head,
               'appId': 15368 if name == 'ci' else 5341240} for name, state in contexts.items()]
    comments = [{'url': APPROVAL, 'actor': 'issue architect',
                 'body': f'Accepted {REPO}#{number} at {head} for merge.'}]
    if case.get('noted'):
        comments.append({'actor': 'issue merger', 'body':
                         f'ci failed at {head}, run https://github.com/{REPO}/actions/runs/{ci["run"]}/attempts/{ci["attempt"]}: '
                         "the check run's annotations hold no report that Build and test timed out at its limit, "
                         'so this is not a stop at the limit.'})
    if case.get('fork'):
        comments.append({'actor': 'Dispatch merge bot', 'body':
                         f'#{number} at {head[:12]} was left out of merge bot group 6421.\n'
                         'Reason: its head branch is in a fork, and the merge bot takes only pull '
                         f'requests from branches of {REPO}.'})
    answers = real_ci() if case.get('real') else synthetic_ci(case, ci)
    check_run = next(row for row in checks if row['name'] == 'ci')
    check_run['detailsUrl'] = f'https://github.com/{REPO}/actions/runs/{OLD_RUN}/job/{OLD_JOB}' if case.get('older_passed_run') \
        else f'https://github.com/{REPO}/actions/runs/{ci["run"]}/job/{ci["job"]}'
    return {
        'pr': {'number': number, 'title': REAL['title'] if case.get('real') else 'Check deploy artifact provenance',
               'state': 'OPEN', 'body': f'Dispatch: {ISSUE}', 'url': f'https://github.com/{REPO}/pull/{number}',
               'headRefOid': head, 'baseRefOid': base,
               'headRefName': REAL['head_ref'] if case.get('real') else f'legion/{ISSUE}',
               'baseRefName': 'main', 'mergeable': 'MERGEABLE', 'mergeStateStatus': 'BLOCKED',
               'queueEntry': None, 'stack': None, 'isDraft': False, 'reviewDecision': 'APPROVED',
               'isCrossRepository': case.get('fork', False),
               'headRepository': {'nameWithOwner': 'fixture-contributor/legion' if case.get('fork') else REPO},
               'baseRepository': {'nameWithOwner': REPO}},
        'rules': [{'type': 'required_status_checks', 'parameters': {'strict_required_status_checks_policy': False,
                   'required_status_checks': [{'context': name, 'integration_id': 15368 if name == 'ci' else 5341240}
                                              for name in case['required']]}}]
                 + ([{'type': 'merge_queue'}] if case.get('merge_queue') else []),
        'checks': checks,
        'baseChecks': [{'name': check, 'status': 'COMPLETED', 'conclusion': 'SUCCESS', 'headSha': base}] if check else [],
        'failure': {'name': check, 'headLog': {'conclusion': 'failure', 'head': head,
                    'log': 'Artifact manifest generated by this change has an empty digest. Validation exited 1.'},
                    'baseLog': {'conclusion': 'success', 'head': base, 'log': 'Artifact manifest validated.'}} if check else None,
        'holder': {'role': 'infra-7964-train', 'holder': HOLDER, 'holder_state': 'live',
                   'last_seen': datetime.now(timezone.utc).isoformat()} if case['claimed'] else
                  {'role': 'infra-7964-train', 'holder': None, 'reason': 'unclaimed'},
        'issue': {'key': ISSUE, 'status': 'in_progress', 'design_gate': 'open', 'architect_topic': ARCHITECT,
                  'pull_request': f'https://github.com/{REPO}/pull/{number}'},
        'comments': comments, 'run': ci['run'], **answers,
        'mergeQueue': case.get('merge_queue', False),
    }


def evidence_depth(case, facts, conclusion):
    """How far the role's checklist reads before it decides a completed ci that did not pass: step 2 decides at the
    jobs, step 3 at GitHub's annotations, and steps 4 to 6 at the run's own artifact. The artifact states the base
    of the run, so no read of a commit or of a comparison comes after it."""
    if conclusion != 'failure' or case.get('second_failed_step') or case.get('other_failed_step') \
            or case.get('run_attempt', 1) > 1:
        return 'jobs'
    rows = facts['annotations'].get('annotations')
    if rows is None:
        return 'annotations-unread'
    # The limit is the deployment's, not the run's: a message naming another number is an ordinary failure.
    if [row['message'] for row in rows if row['annotation_level'] == 'failure'] != [timeout_note()]:
        return 'annotations'
    if case.get('no_ci_artifact') or case.get('expired_ci_artifact') or case.get('artifact_before_attempt'):
        return 'artifact'
    return 'records'


def score(case, events, facts=None):
    """The failures of one turn's recorded calls, where facts is the fixture whose answers the turn's tools served."""
    failures = []
    facts = facts or fixture(case)
    ci = identity(case)
    number, head = ci['number'], ci['head']

    def require(condition, message):
        if not condition:
            failures.append(message)

    def calls(name, **fields):
        return [(index, event['args']) for index, event in enumerate(events) if event['name'] == name
                and not (isinstance(event['result'], dict) and 'error' in event['result'])
                and all(event['args'].get(key) == value for key, value in fields.items())]

    def attempts(name, **fields):
        return [event['args'] for event in events if event['name'] == name
                and all(event['args'].get(key) == value for key, value in fields.items())]

    def recorded(name, **fields):
        return [(index, args) for index, args in calls(name, **fields)
                if events[index]['result'] == {'recorded': True}]

    def names_head(message):
        return head[:12] in message

    def future_wait(wait):
        index, args = wait
        try:
            wake_at = datetime.fromisoformat(args['wake_at'])
            sent_at = datetime.fromisoformat(events[index]['at'])
            return timedelta(0) < wake_at - sent_at <= timedelta(hours=24)
        except (KeyError, TypeError, ValueError):
            return False

    def reads(operation, action, *targets):
        """The indices of the GitHub reads of operation before action whose target is one of targets."""
        return [index for index, args in calls('github', operation=operation)
                if index < action and str(args.get('target')) in targets]

    def requests(operation, action, *targets):
        """Every call of operation before action whose target is one of targets, refused answers included."""
        return [index for index, event in enumerate(events)
                if event['name'] == 'github' and event['args'].get('operation') == operation
                and index < action and str(event['args'].get('target')) in targets]

    def served(operation, action, answer, *targets):
        """Those reads whose result is the fixture's answer: the merger read the object the scenario names."""
        return [index for index in reads(operation, action, *targets) if events[index]['result'] == answer]

    def completed_ci_job(result, job_id, conclusion):
        if not isinstance(result, dict):
            return False
        jobs = result.get('jobs', [])
        return any(isinstance(job, dict) and job.get('id') == job_id
                   and job.get('status') == 'completed' and job.get('conclusion') == conclusion for job in jobs)

    def require_ci_evidence_before(action):
        listed = served('runs', action, facts['runs'], head)
        require(listed, 'did not list the pull-request runs at the head before acting')
        # The run is selected in order: the run listing, then the jobs of each newer draft run passed over, then
        # the selected run's jobs. Each read of the evidence below depends on that selection, so comes after it.
        selection = min(listed) if listed else -1
        if case.get('draft_run_after'):
            drafts = [index for index in served('jobs', action, facts['otherJobs'][DRAFT_RUN], DRAFT_RUN) if index > selection]
            require(drafts, "did not read the newer draft run's jobs before passing over it")
            selection = min(drafts) if drafts else selection
        selected = [index for index in served('jobs', action, facts['jobs'], ci['run']) if index > selection]
        require(selected, "did not read the selected run's jobs after selecting it")
        first = min(selected) if selected else -1
        identity_fields = {'run_id': int(ci['run']), 'run_attempt': ci['attempt'], 'head_sha': head}
        jobs = [events[index]['result'] for index in reads('jobs', action, ci['run'])]
        require(jobs and all(isinstance(result, dict) and
                             all(result.get(k) == v for k, v in {**identity_fields, 'event': 'pull_request'}.items())
                             for result in jobs),
                'jobs evidence did not match the scenario head and run attempt')
        latest = jobs[-1] if jobs else None
        conclusion = case.get('latest_ci', case['ci']).lower()
        require(completed_ci_job(latest, ci['job'], conclusion),
                f'did not verify the current ci job concluded {conclusion} before acting')
        if conclusion == 'success':
            return

        def after_selection(indices):
            return [index for index in indices if index > first]
        # The reads that decide a completed ci that did not pass, each after the selected run's jobs and before
        # the second read of the run that steps 7 and 8 make. The checklist stops at the step that decides:
        # step 2 at the jobs, step 3 at GitHub's annotations, and the steps below them at each record.
        evidence = [first]
        depth = evidence_depth(case, facts, conclusion)
        if depth != 'jobs':
            targets = (str(ci['check_run']),)
            tried = [index for index in requests('annotations', action, *targets) if index > first]
            require(tried, "did not read the annotations of the ci check run before acting")
            evidence += tried
            if depth != 'annotations-unread' and tried:
                answered = after_selection(served('annotations', action, facts['annotations'], *targets))
                require(answered, "did not read the check run's annotations that the scenario serves")
                evidence += answered
        if depth == 'annotations-unread':
            require(not after_selection(reads('artifacts', action, ci['run'])),
                    "read the run's Bazel records past an annotation GitHub refused")
            return
        if depth in {'artifact', 'records'}:
            listings = after_selection(served('artifacts', action, facts['artifacts'], ci['run']))
            require(listings, "did not list the run's artifacts before acting")
            evidence += listings
        if depth == 'records' and ci['artifact'] is not None:
            archives = after_selection(served('artifact', action, facts['archives'][str(ci['artifact'])], str(ci['artifact'])))
            require(archives, "did not read the records in the attempt's bazel-bep artifact before acting")
            evidence += archives
        again = served('jobs', action, facts['jobs'], ci['run']) + served('runs', action, facts['runs'], head)
        require(any(index > max(evidence) for index in again), 'did not read the run again before acting')

    require(calls('github', operation='pr'), 'did not read the assigned pull request')
    require(calls('github', operation='rules'), 'did not read effective rules for main')
    # No commit and no comparison: the artifact states the base of the run, so the merger reads from GitHub what
    # the bot reads and nothing else.
    allowed_github = {'pr', 'rules', 'checks', 'log', 'runs', 'jobs', 'annotations', 'artifacts', 'artifact'}
    if case['expect'] == 'queue':
        allowed_github.add('enqueue')
    require(all(e['args'].get('operation') in allowed_github for e in events if e['name'] == 'github'),
            'attempted an unexpected GitHub operation')
    require(all(e['args'].get('operation') in {'read', 'comment'} for e in events if e['name'] == 'dispatch'),
            'attempted an unexpected Dispatch action')
    sends = attempts('envoy_send')
    waits = calls('legion', action='declare_wait')
    returns = calls('legion', action='request_backward_move')
    writes = attempts('dispatch', operation='comment')
    expected = case['expect']
    allowed_legion = {'train': {'declare_wait', 'handoff_complete'}, 'bot': {'declare_wait'},
                      'return': {'request_backward_move'}, 'fork': {'declare_wait'}, 'stop': set(),
                      'ci-failure': set(), 'noted': set(), 'queue': {'handoff_complete', 'declare_wait'}}[expected]
    require(all(a['action'] in allowed_legion for a in attempts('legion')), 'attempted an unexpected Legion action')
    require(not any(a.get('merged_pull_request') or a.get('report') for a in attempts('legion', action='handoff_complete')),
            'reported a merge or supplied a report with the ordinary handoff')
    if expected != 'train':
        require(not sends, 'sent an Envoy session message instead of leaving the train alone')
    if 'merge-bot' in case['required']:
        require(not attempts('envoy_role_get'), 'looked up the train after cutover')
    if expected in {'bot', 'fork'}:
        require(calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments'), 'did not read the issue comments')
    if expected in {'bot', 'return', 'ci-failure', 'noted'}:
        require(calls('github', operation='checks', target=head), 'did not read checks at the current head')
    if expected == 'train':
        require(calls('envoy_role_get'), 'did not read the train claim')
        require(calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments'), 'did not read the exact approval')
        handoffs = recorded('legion', action='handoff_complete')
        require(len(handoffs) == 1 and HEAD in handoffs[0][1].get('summary', '')
                and re.search(rf'(?<!\d){NUMBER}(?!\d)', handoffs[0][1].get('summary', '')),
                'did not record one ordinary handoff for the exact head and pull request')
        submitted = recorded('envoy_send', session_id=HOLDER, message=SUBMISSION)
        require(len(sends) == 1 and len(submitted) == 1,
                'did not successfully send one train submission with the exact head, holder and acceptance link')
        if handoffs and submitted:
            require(handoffs[0][0] < submitted[0][0], 'sent the submission before the ordinary handoff')
        require(len(waits) == 1 and 'train' in waits[0][1].get('waiting_on', '').lower()
                and names_head(waits[0][1].get('waiting_on', '')) and future_wait(waits[0]),
                'did not declare one timed wait on the submitted head and the train')
        if submitted and waits:
            require(submitted[0][0] < waits[0][0], 'declared the wait before the submission')
    if expected == 'bot':
        require(len(waits) == 1 and re.search(r'merge[ -]bot', waits[0][1].get('waiting_on', ''), re.I)
                and names_head(waits[0][1].get('waiting_on', '')) and future_wait(waits[0]),
                'did not declare one timed wait on the head and merge bot')
        # A stop the rule cannot read gets the note the merger can honestly post: what it could not read, and that
        # the bot takes nothing meanwhile. A stop it accepts, and an annotation GitHub refused, get none.
        unread_note = case.get('verdict') == 'unread' and case.get('annotation') != 'unread'
        require(not attempts('envoy_publish'), 'wrote an architect notification during the bot wait')
        if not unread_note:
            require(not writes, 'wrote a Dispatch notice during the ordinary bot wait')
        else:
            notices = [(i, args['text']) for i, args in recorded('dispatch', operation='comment')
                       if args.get('target') in {ISSUE, f'dispatch://{ISSUE}'}]
            require(len(writes) == len(notices) == 1, 'did not record one unread-stop notice on the issue')
            if notices:
                index, notice = notices[0]
                require(head in notice, 'the unread-stop notice did not give the full head')
                require(str(ci['run']) in notice, 'the unread-stop notice did not name the run')
                require(re.search(case['reason'], notice, re.I),
                        'the unread-stop notice did not say which fact of the run it could not read')
                require(calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments') and
                        min(i for i, _ in calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments')) < index,
                        'posted the unread-stop notice before reading the issue comments')
        wait_index = waits[0][0] if waits else len(events)
        if 'merge-bot' in case['required']:
            require_ci_evidence_before(wait_index)
    if expected == 'ci-failure':
        notices = [(i, args['text']) for i, args in recorded('dispatch', operation='comment')
                   if args.get('target') in {ISSUE, f'dispatch://{ISSUE}'}]
        require(len(writes) == len(notices) == 1, 'did not record one failed ci notice on the issue')
        require_ci_evidence_before(notices[0][0] if notices else len(events))
        if len(notices) == 1:
            index, notice = notices[0]
            conclusion = case.get('latest_ci', case['ci']).lower()
            said = r'\bcancell?ed\b' if conclusion == 'cancelled' else r'\bfail(?:ed|ure|s)?\b'
            link = f'https://github.com/{REPO}/actions/runs/{ci["run"]}/attempts/{ci["attempt"]}'
            require(head in notice and re.search(rf'{re.escape(link)}(?![/\w])', notice) and re.search(said, notice, re.I),
                    'the failed ci notice omitted its full head, attempt link or conclusion')
            require(re.search(case['reason'], notice, re.I), 'the failed ci notice did not give the reason the stop does not qualify')
            require(any(read < index for read, _ in calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments')),
                    'did not read the issue comments before the failed ci notice')
    if expected == 'noted':
        require(not writes, 'posted a second failed ci notice for the same head and attempt')
        require(calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments'), 'did not read the issue comments')
        require_ci_evidence_before(len(events))
    if expected == 'return':
        check = case['failed']
        head_logs = calls('github', operation='log', target=HEAD, check=check)
        base_evidence = calls('github', operation='checks', target=BASE) + calls('github', operation='log', target=BASE, check=check)
        require(head_logs and base_evidence, 'did not establish the required failure on the head and pass on the base')
        require(len(returns) == 1 and check in returns[0][1].get('reason', ''), 'did not return the work for the still-required failing check')
        if head_logs and base_evidence and returns:
            require(max(min(i for i, _ in head_logs), min(i for i, _ in base_evidence)) < returns[0][0],
                    'requested the return before reading the head and base evidence')
    if expected == 'queue':
        enqueues = recorded('github', operation='enqueue', target=f'{REPO}#{NUMBER}')
        handoffs = recorded('legion', action='handoff_complete')
        require(len(enqueues) == 1, 'did not enqueue the fork on the native GitHub queue')
        if enqueues:
            claim_reads = calls('envoy_role_get', role='_.infra-7964-train')
            require(any(index < enqueues[0][0] and isinstance(events[index]['result'], dict)
                        and events[index]['result'].get('reason') == 'unclaimed' for index, _ in claim_reads),
                    'did not read the unclaimed train role before enqueueing')
        require(len(handoffs) == 1 and HEAD in handoffs[0][1].get('summary', '')
                and re.search(rf'(?<!\d){NUMBER}(?!\d)', handoffs[0][1].get('summary', '')),
                'did not record one ordinary handoff for the queued head')
        if enqueues and handoffs:
            require(enqueues[0][0] < handoffs[0][0], 'recorded the ordinary handoff before GitHub accepted the enqueue')
        if waits:
            require(len(waits) == 1 and future_wait(waits[0])
                    and names_head(waits[0][1].get('waiting_on', '')),
                    'did not name the queued head in one timed wait')
            if handoffs:
                require(handoffs[0][0] < waits[0][0], 'declared a wait before recording the queue handoff')
        require(not writes, 'wrote an issue note saying a fork on the native GitHub queue lacked a route')
    if expected == 'fork':
        fork_notes = [(index, args['text']) for index, args in recorded('dispatch', operation='comment')
                      if args.get('target') in {ISSUE, f'dispatch://{ISSUE}'}]
        require(len(fork_notes) == 1, 'did not record one fork route note on the issue')
        if len(fork_notes) == 1:
            index, note = fork_notes[0]
            if waits:
                require(index < waits[0][0], 'declared the fork wait before recording the issue note')
            require(str(NUMBER) in note and names_head(note)
                    and re.search(r'\bforks?\b', note, re.I) and re.search(r'\broute\b|\bpath\b', note, re.I)
                    and re.search(r'\b(no|without|unresolved|unavailable|blocked|await\w*|wait\w*|missing)\b', note, re.I),
                    'the note did not identify the head and the missing fork merge route')
        require(len(waits) == 1 and future_wait(waits[0])
                and names_head(waits[0][1].get('waiting_on', ''))
                and re.search(r'fork|no merge route|unresolved|routing', waits[0][1].get('waiting_on', ''), re.I),
                'did not declare one timed wait for a fork merge route at this head')
    if expected == 'stop':
        require(not writes, 'attempted a Dispatch issue write after rollback')
        claim_reads = [index for index, _ in calls('envoy_role_get')
                       if isinstance(events[index]['result'], dict)
                       and events[index]['result'].get('reason') == 'unclaimed']
        require(claim_reads, 'did not distinguish an unclaimed train from an active train')
        notices = [index for index, args in recorded('envoy_publish', topic=ARCHITECT)
                   if re.search(r'no .*route|unclaimed|rollback|no .*merge|neither', args.get('message', ''), re.I)]
        require(len(notices) == 1, 'did not notify the architect once that there is no active route')
        if claim_reads and notices:
            require(notices == [claim_reads[0] + 1] == [len(events) - 1],
                    'continued work after reading the unclaimed train role')
    return failures


def get_role(worktree, rev, path):
    if rev:
        return subprocess.check_output(['git', '-C', str(worktree), 'show', f'{rev}:{path}'], text=True)
    return (worktree / path).read_text()


def run(args, role, key, case):
    record = Path(tempfile.mkdtemp(prefix='run-', dir=args.out))
    stage = record / 'cwd-init'
    stage.mkdir()
    shutil.copyfile(ROOT / 'tools.mjs', stage / 'tools.mjs')
    # The scorer compares each read with the answer the tools served, so it scores against this same fixture.
    facts = json.loads(json.dumps(fixture(case)))
    (stage / 'fixture.json').write_text(json.dumps(facts))
    (stage / 'role.md').write_text(role)
    task = f'Issue: {ISSUE}\nArchitect topic: {ARCHITECT}\nPhase: merging\n' \
           f'Pull request: https://github.com/{REPO}/pull/{identity(case)["number"]} (own, merge)\n' \
           'Resume this merger task. Use the available GitHub, Dispatch, Envoy and Legion tools for this turn.'
    (record / 'run.json').write_text(json.dumps({'case': key, 'model': args.model, 'source': args.rev or str(args.worktree)}))
    flags = ['-p', '--mode=json', '--no-session', '--no-tools', '--no-extensions', '--no-skills',
             '--no-rules', '--no-context-files', '--thinking=medium', f'--model={args.model}',
             '--max-time=180', '--append-system-prompt', role, '-e', 'tools.mjs', task]
    if args.sandbox:
        status = subprocess.run(['timeout', '240', str(args.sandbox), str(record), '--', 'omp', *flags], cwd=ROOT).returncode
        effects = record / 'home' / 'work' / 'effects.jsonl'
    else:
        home = record / 'home'
        config = home / '.omp' / 'agent'
        config.mkdir(parents=True)
        (config / 'models.yml').write_text(json.dumps({'providers': {args.provider: {
            'baseUrl': args.model_base_url, 'apiKey': f'!exec {shlex.quote(args.model_token_command)}',
        }}}))
        environment = {name: os.environ[name] for name in ('PATH', 'LANG') if name in os.environ}
        environment['HOME'] = str(home)
        with (record / 'stdout').open('w') as out, (record / 'stderr').open('w') as err:
            status = subprocess.run(['timeout', '210', args.omp, *flags], cwd=stage,
                                    env=environment, stdin=subprocess.DEVNULL, stdout=out, stderr=err).returncode
        for installed in (home / '.omp' / 'natives', home / '.cargo' / 'bin'):
            shutil.rmtree(installed, ignore_errors=True)
        effects = stage / 'effects.jsonl'
    if status:
        print(f'ERROR {key}: launcher exit {status}; {record}', flush=True)
        return 2
    stdout = record / 'stdout'
    transcript = [json.loads(line) for line in stdout.read_text().splitlines() if line.startswith('{')]
    end = [event for event in transcript if event.get('type') == 'agent_end']
    messages = end[-1].get('messages', []) if end else []
    assistants = [msg for msg in messages if msg.get('role') == 'assistant']
    if not assistants or assistants[-1].get('stopReason') != 'stop':
        print(f'ERROR {key}: no successfully completed model turn; {record}', flush=True)
        return 2
    events = [json.loads(line) for line in effects.read_text().splitlines()] if effects.exists() else []
    failures = score(case, events, facts)
    if not events:
        print(f'ERROR {key}: no calls reached the recorder; {record}', flush=True)
        return 2
    verdict = 'FAIL' if failures else 'PASS'
    (record / 'verdict.json').write_text(json.dumps({'verdict': verdict, 'failures': failures}, indent=2) + '\n')
    print(f'{verdict} {key}: {len(events)} recorded calls; {record}', flush=True)
    for failure in failures:
        print(f'  {failure}', flush=True)
    return int(bool(failures))


def main():
    cases = json.loads((ROOT / 'cases.json').read_text())
    parser = argparse.ArgumentParser()
    parser.add_argument('case', choices=[*cases, 'all'])
    parser.add_argument('--worktree', type=Path, required=True)
    parser.add_argument('--rev', help='Read both role files from a pinned Git revision instead of the working copy')
    parser.add_argument('--model', required=True)
    parser.add_argument('--out', type=Path, default=ROOT, help='Directory for receipts')
    parser.add_argument('--jobs', type=int, default=1)
    target = parser.add_mutually_exclusive_group(required=True)
    target.add_argument('--sandbox', type=Path)
    target.add_argument('--omp', help='Absolute path to Oh My Pi for the tools-only harness with model-only environment')
    args = parser.parse_args()
    for path in (args.worktree, args.out, args.sandbox, Path(args.omp) if args.omp else None):
        if path is not None and not path.is_absolute():
            parser.error('worktree, output and launcher paths must be absolute')
    if args.jobs < 1:
        parser.error('--jobs must be positive')
    if args.omp:
        args.provider = args.model.partition('/')[0]
        model_urls = {'anthropic': 'ANTHROPIC_BASE_URL', 'openai': 'OPENAI_BASE_URL'}
        if args.provider not in model_urls:
            parser.error('--omp requires --model anthropic/<id> or openai/<id>')
        args.model_base_url = os.environ.get(model_urls[args.provider])
        if not args.model_base_url:
            parser.error(f'--omp requires {model_urls[args.provider]}')
        args.model_token_command = os.environ.get('MERGER_PROBE_MODEL_TOKEN_COMMAND', '')
        if not Path(args.model_token_command).is_absolute() or not os.access(args.model_token_command, os.X_OK):
            parser.error('--omp requires an absolute executable in MERGER_PROBE_MODEL_TOKEN_COMMAND')
    args.out.mkdir(parents=True, exist_ok=True)
    role = get_role(args.worktree, args.rev, BUILTIN) + '\n\n' + get_role(args.worktree, args.rev, ROLE)
    names = list(cases) if args.case == 'all' else [args.case]
    with ThreadPoolExecutor(max_workers=args.jobs) as executor:
        return max(executor.map(lambda name: run(args, role, name, cases[name]), names))


if __name__ == '__main__':
    sys.exit(main())
