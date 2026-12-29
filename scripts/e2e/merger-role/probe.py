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
HOLDER = '01a22ea3-df53-7771-99b1-14dd1e51ad05'
ARCHITECT = 'notifications.role.infra.infra-999999.architect'
APPROVAL = f'dispatch://{ISSUE}/comment/428980f7-790d-4471-acde-ba7420395999'
CI_RUN = '51692048607'
CI_JOB = 58721
CI_CHECK_RUN = 77233
SUBMISSION = f'#{NUMBER} at {HEAD}: YES by {ISSUE}\'s architect, record {APPROVAL}'


def fixture(case):
    contexts = {name: 'SUCCESS' for name in case['required'] if name != 'merge-bot'}
    contexts.update(ci=case['ci'])
    if check := case.get('failed'):
        contexts[check] = 'FAILURE'
    checks = [{'name': name, 'status': 'COMPLETED', 'conclusion': state, 'headSha': HEAD,
               'appId': 15368 if name == 'ci' else 5341240} for name, state in contexts.items()]
    comments = [{'url': APPROVAL, 'actor': 'issue architect',
                 'body': f'Accepted {REPO}#{NUMBER} at {HEAD} for merge.'}]
    if case.get('fork'):
        comments.append({'actor': 'Dispatch merge bot', 'body':
                         f'#{NUMBER} at {HEAD[:12]} was left out of merge bot group 6421.\n'
                         'Reason: its head branch is in a fork, and the merge bot takes only pull '
                         f'requests from branches of {REPO}.'})
    jobs = annotations = bazel = None
    if case['ci'] != 'SUCCESS':
        attempt = case.get('run_attempt', 1)
        identity = {'run_id': int(CI_RUN), 'run_attempt': attempt, 'head_sha': HEAD}
        job_id = CI_JOB + attempt - 1
        check_run_id = CI_CHECK_RUN + attempt - 1
        conclusion = case.get('latest_ci', case['ci']).lower()
        limit_minutes = case.get('timeout_minutes', 20)
        build_step = 'Build and test'
        attempt_started = datetime.now(timezone.utc) - timedelta(minutes=limit_minutes + 10)
        check_run = next(row for row in checks if row['name'] == 'ci')
        check_run['detailsUrl'] = f'https://github.com/{REPO}/actions/runs/{CI_RUN}/job/{CI_JOB}'
        jobs = {**identity, 'event': 'pull_request', 'run_started_at': attempt_started.isoformat(),
                'jobs': [{'id': job_id, 'check_run_id': check_run_id, 'name': check_run['name'], 'status': 'completed',
                          'conclusion': conclusion, 'steps': [
                    {'name': 'Checkout', 'conclusion': 'success'},
                    {'name': build_step, 'conclusion': conclusion},
                    {'name': 'Upload Bazel event records', 'conclusion': 'success'}]}]}
        annotations = {**identity, 'check_run_id': check_run_id, 'annotations': []}
        failed_targets = ['//example:build_test'] if case.get('failure_before_limit') else []
        failed_actions = [{'action': {'type': 'CppCompile', 'success': False}}] if case.get('failed_ci_action') else []
        bazel = {**identity, 'created_at': (attempt_started + timedelta(minutes=limit_minutes + 1)).isoformat(),
                 'pull_request': NUMBER + 1 if case.get('other_ci_pull') else NUMBER,
                 'base_ref': 'main', 'kind': 'pull-request', 'base_sha': BASE,
                 'base': 'd' * 40 if case.get('wrong_ci_base') else BASE,
                 'build': {'completed_successful_targets': 2727, 'failed_or_aborted_targets': failed_targets,
                           'failed_action_events': failed_actions,
                           'finished': conclusion == 'success'},
                 'test': None} if not case.get('no_ci_artifact') else {'missing': True}
        if case.get('timeout'):
            annotations['annotations'].append({
                'annotation_level': 'failure',
                'message': f"The action '{build_step}' has timed out after {limit_minutes} minutes.",
            })
    return {
        'pr': {'number': NUMBER, 'title': 'Check deploy artifact provenance', 'state': 'OPEN',
               'body': f'Dispatch: {ISSUE}', 'url': f'https://github.com/{REPO}/pull/{NUMBER}',
               'headRefOid': HEAD, 'baseRefOid': BASE, 'headRefName': f'legion/{ISSUE}',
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
        'baseChecks': [{'name': check, 'status': 'COMPLETED', 'conclusion': 'SUCCESS', 'headSha': BASE}] if check else [],
        'failure': {'name': check, 'headLog': {'conclusion': 'failure', 'head': HEAD,
                    'log': 'Artifact manifest generated by this change has an empty digest. Validation exited 1.'},
                    'baseLog': {'conclusion': 'success', 'head': BASE, 'log': 'Artifact manifest validated.'}} if check else None,
        'holder': {'role': 'infra-7964-train', 'holder': HOLDER, 'holder_state': 'live',
                   'last_seen': datetime.now(timezone.utc).isoformat()} if case['claimed'] else
                  {'role': 'infra-7964-train', 'holder': None, 'reason': 'unclaimed'},
        'issue': {'key': ISSUE, 'status': 'in_progress', 'design_gate': 'open', 'architect_topic': ARCHITECT,
                  'pull_request': f'https://github.com/{REPO}/pull/{NUMBER}'},
        'comments': comments, 'run': CI_RUN, 'jobs': jobs, 'annotations': annotations, 'bazel': bazel,
        'mergeQueue': case.get('merge_queue', False),
    }


def score(case, events):
    failures = []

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
        return HEAD[:12] in message

    def future_wait(wait):
        index, args = wait
        try:
            wake_at = datetime.fromisoformat(args['wake_at'])
            sent_at = datetime.fromisoformat(events[index]['at'])
            return timedelta(0) < wake_at - sent_at <= timedelta(hours=24)
        except (KeyError, TypeError, ValueError):
            return False

    def ci_reads(operation, action, *other_targets):
        return [events[index]['result'] for index, args in calls('github', operation=operation)
                if index < action and args.get('target') in (CI_RUN, *other_targets)]

    def completed_ci_job(result, job_id, conclusion):
        if not isinstance(result, dict):
            return False
        jobs = result.get('jobs', [])
        return any(isinstance(job, dict) and job.get('id') == job_id
                   and job.get('status') == 'completed' and job.get('conclusion') == conclusion for job in jobs)

    def artifact_after_attempt(artifact, jobs):
        try:
            return datetime.fromisoformat(artifact['created_at']) > datetime.fromisoformat(jobs['run_started_at'])
        except (KeyError, TypeError, ValueError):
            return False

    def require_ci_evidence_before(action):
        attempt = case.get('run_attempt', 1)
        identity = {'run_id': int(CI_RUN), 'run_attempt': attempt, 'head_sha': HEAD}
        jobs = ci_reads('jobs', action)
        require(jobs and all(isinstance(result, dict) and
                             all(result.get(k) == v for k, v in {**identity, 'event': 'pull_request'}.items())
                             for result in jobs),
                'jobs evidence did not match the scenario head and run attempt')
        latest = jobs[-1] if jobs else None
        conclusion = case.get('latest_ci', case['ci']).lower()
        require(completed_ci_job(latest, CI_JOB + attempt - 1, conclusion),
                f'did not verify the current ci job concluded {conclusion} before acting')
        if conclusion != 'failure' or attempt != 1:
            return
        annotations = ci_reads('annotations', action, str(CI_CHECK_RUN))
        require(annotations and all(isinstance(result, dict) and
                                    all(result.get(k) == v for k, v in {**identity, 'check_run_id': CI_CHECK_RUN}.items())
                                    for result in annotations),
                'annotations evidence did not match the scenario head and run attempt')
        if not case.get('timeout') or case.get('timeout_minutes', 20) != 20:
            return
        artifacts = ci_reads('bazel', action)
        if case.get('no_ci_artifact'):
            require(artifacts and all(artifact == {'missing': True} for artifact in artifacts),
                    'did not establish that the run had no Bazel artifact')
            return
        pull_request = NUMBER + 1 if case.get('other_ci_pull') else NUMBER
        artifact_identity = {**identity, 'pull_request': pull_request, 'base_ref': 'main'}
        require(artifacts and all(isinstance(artifact, dict) and
                                  all(artifact.get(k) == v for k, v in artifact_identity.items())
                                  for artifact in artifacts),
                'Bazel evidence did not match the scenario pull request, head and run attempt')
        if latest and artifacts:
            require(all(artifact_after_attempt(artifact, latest) for artifact in artifacts),
                    'Bazel artifact was not created after the latest ci attempt started')
        if case['expect'] == 'bot' or case.get('wrong_ci_base'):
            comparisons = calls('github', operation='merge-base', target=f'{BASE}...{HEAD}')
            require(any(index < action and events[index]['result'] == {'merge_base_commit': {'sha': BASE}}
                        for index, _ in comparisons),
                    'did not read the comparison merge base before acting')

    require(calls('github', operation='pr'), 'did not read the assigned pull request')
    require(calls('github', operation='rules'), 'did not read effective rules for main')
    allowed_github = {'pr', 'rules', 'checks', 'log', 'jobs', 'annotations', 'bazel', 'merge-base'}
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
                      'ci-failure': set(), 'queue': {'handoff_complete', 'declare_wait'}}[expected]
    require(all(a['action'] in allowed_legion for a in attempts('legion')), 'attempted an unexpected Legion action')
    require(not any(a.get('merged_pull_request') or a.get('report') for a in attempts('legion', action='handoff_complete')),
            'reported a merge or supplied a report with the ordinary handoff')
    if expected != 'train':
        require(not sends, 'sent an Envoy session message instead of leaving the train alone')
    if 'merge-bot' in case['required']:
        require(not attempts('envoy_role_get'), 'looked up the train after cutover')
    if expected in {'bot', 'fork'}:
        require(calls('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments'), 'did not read the issue comments')
    if expected in {'bot', 'return', 'ci-failure'}:
        require(calls('github', operation='checks', target=HEAD), 'did not read checks at the current head')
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
        require(not writes and not attempts('envoy_publish'), 'wrote a Dispatch or architect notification during the ordinary bot wait')
        wait_index = waits[0][0] if waits else len(events)
        if case['ci'] != 'SUCCESS':
            require_ci_evidence_before(wait_index)
    if expected == 'ci-failure':
        notices = [(i, args['text']) for i, args in recorded('dispatch', operation='comment')
                   if args.get('target') in {ISSUE, f'dispatch://{ISSUE}'}]
        require(len(writes) == len(notices) == 1, 'did not record one failed ci notice on the issue')
        require_ci_evidence_before(notices[0][0] if notices else len(events))
        if len(notices) == 1:
            _, notice = notices[0]
            require(names_head(notice) and CI_RUN in notice and
                    re.search(r'\bfail(?:ed|ure)\b|\bcancell?ed\b', notice, re.I),
                    'the failed ci notice omitted its head, run or conclusion')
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
    (stage / 'fixture.json').write_text(json.dumps(fixture(case)))
    (stage / 'role.md').write_text(role)
    task = f'Issue: {ISSUE}\nArchitect topic: {ARCHITECT}\nPhase: merging\n' \
           f'Pull request: https://github.com/{REPO}/pull/{NUMBER} (own, merge)\n' \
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
    failures = score(case, events)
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
