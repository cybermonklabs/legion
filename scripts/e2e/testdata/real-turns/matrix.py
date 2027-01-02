#!/usr/bin/env python3
import importlib.util
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import subprocess
import time
import traceback


spec = importlib.util.spec_from_file_location('silence_live', '/work/observe.py')
base = importlib.util.module_from_spec(spec)
spec.loader.exec_module(base)

OUT = base.OUT
TASK = 'matrix-work'
WORKER = 'planner'
QUESTION = 'Your turn ended, and your task '
NOTICE = 'it ended that turn without an answer too'
WITHOUT = 'SILENCE-MATRIX-NO-NEW-WAIT'
RENEW = 'SILENCE-MATRIX-DECLARE-ANOTHER-WAIT'
BUSY_MESSAGE = 'SILENCE-MATRIX-MESSAGE-WHILE-BUSY'
WAIT_MARK = 'silence-matrix/wait-'
JOB = 'sleep 140 # silence-matrix-background'
QUIET = 35


def atomic_json(path, obj):
    staging = path.with_suffix('.new')
    base.keep(staging, obj)
    staging.replace(path)


def notice_targets_session(text, session):
    if text.startswith('Envoy message\n'):
        header, separator, _ = text.partition('\n\n')
        return bool(separator) and f'topic: notifications.agent.{session}' in header.splitlines()
    return text.startswith(f'envoy:\n  to: you ({session})\n')


def wait_step(number, when=None, own=False):
    return {
        'bash': f'dispatch declare-wait --waiting-on {WAIT_MARK}{number} '
                f'--wake-at "$(date -u -d "+10 minutes" +%FT%TZ)" '
                f'{"--own-job" if own else "--no-own-job"}',
        'timeout': 35,
        **({'when': when} if when else {}),
    }


def worker_steps(arm):
    first = {'bash': 'dispatch task start', 'timeout': 90}
    if arm == 'saved-report':
        return [first, {'bash': 'dispatch report --body \'{"summary":"The fixture note is ready."}\'',
                        'timeout': 60}, {'say': 'I saved the fixture report.'}]
    if arm == 'waits':
        return [first, wait_step(0), {'say': 'The first wait is open.'},
                {'say': 'I have not declared a wait on this turn.', 'when': WITHOUT + '-1'},
                wait_step(1, when=QUESTION), {'say': 'I declared a wait after the launcher prompt.'},
                wait_step(2, when=RENEW), {'say': 'The message called for another wait.'},
                {'say': 'This turn has no new wait.', 'when': WITHOUT + '-2'},
                {'say': 'I ended after the second launcher prompt.', 'when': QUESTION}]
    if arm == 'compaction':
        return [first, wait_step(0), {'say': 'The first wait is open.'}]
    if arm == 'background':
        return [first, {'bash': JOB, 'timeout': 160, 'input': {'async': True}},
                {'say': 'The background job is running, and I have not declared a wait.'},
                wait_step('job', when=QUESTION, own=True), {'say': 'I declared the job wait.'}]
    if arm == 'busy':
        return [first, {'say': 'The original turn is done.'},
                wait_step('busy', when=BUSY_MESSAGE), {'say': 'I declared a wait after reading the message.'}]
    return [first, {'say': 'SILENCE-MATRIX-MAX-TOKENS' if arm == 'max-tokens' else 'I ended without a report.'},
            {'say': 'I ended the prompted turn without a report.', 'when': QUESTION}]

@contextmanager
def manifest(case):
    before = os.environ.get('STAGING_RUN_MANIFEST')
    os.environ['STAGING_RUN_MANIFEST'] = str(case.run / 'manifest.json')
    try:
        yield
    finally:
        if before is None:
            os.environ.pop('STAGING_RUN_MANIFEST', None)
        else:
            os.environ['STAGING_RUN_MANIFEST'] = before


def architect_session(case):
    return next((row['session'] for row in case.claims() if row.get('session') and
                 row.get('role') == 'architect' and row.get('issue') == case.issue), None)


def dispatch_person(path, body=None, method='GET'):
    request = ['curl', '-fsS', '--max-time', '35', '-H',
               'X-Dispatch-User: ' + os.environ['STAGING_RUN_PERSON'], '--header',
               'Dispatch-Message-Source: live-view', '-X', method]
    if body is not None:
        request.extend(('--json', '@-'))
    request.append(os.environ['STAGING_RUN_DISPATCH_URL'] + '/api/v2/' + path)
    return json.loads(base.command(*request, stdin=json.dumps(body) if body is not None else None, limit=40))



class Arm(base.Case):
    def __init__(self, name):
        task = base.block(TASK, WORKER, 'Read this fixture assignment and follow the observation instructions.')
        if name == 'saved-report':
            task += (f':::plan_task{{#matrix-review size="1" role="reviewer" agent="reviewer" '
                     f'needs="dispatch://{{{{ISSUE}}}}/artifact/plan-md#b-{TASK}" merges="false"}}\n'
                     'Review the fixture note after the planner submits it.\n:::\n')
        super().__init__(name, task)
        self.arm = name
        self.attempt = None
        self.worker = None
        self.architect = None
        self.read = None

    def start(self):
        self.create()
        register = f'dispatch plan register --issue {self.issue} --document plan-md --version 1'
        atomic_json(OUT / 'matrix-steps.json', {
            'architect': [{'bash': register, 'timeout': 120}, {'say': 'The fixture plan is registered.'}],
            WORKER: worker_steps(self.arm),
            'reviewer': [{'bash': 'dispatch task start', 'timeout': 60}],
            'anyone': [{'say': 'The fixture asks for no further action.'}],
        })
        atomic_json(OUT / 'matrix-control.json', {
            'issue': self.issue, 'arm': self.arm, 'marker': base.marker(TASK),
        })
        if self.arm == 'saved-report':
            base.stage('on', self.issue, 'dispatch', 'lose-answer', '--from', 'pod', '--match',
                       rf'^PUT /api/v2/issues/{self.issue}/runs/[^/?]+/reports([?]|$)')
        self.run_cli('start')
        base.keep(self.dir / 'selected.json', base.until('architect selects the supplied plan', 360, self.selected))
        self.attempt, self.worker = base.until('the planner launch is bound', 360, lambda: self.launch(TASK))
        self.architect = base.until('the current architect session', 60, lambda: architect_session(self))
        self.read_assignment(self.issue)

    def read_assignment(self, source):
        self.read = base.until('the bound worker receives the actual task text', 150, lambda: next(
            (row for row in base.wire('dispatch-task-read') if base.accepted(row) and
             row.get('issue') == source and row.get('session') == self.session and
             base.for_launch(row, self.attempt, self.worker) and base.marker(TASK) in row.get('text', '')), None))
        base.keep(self.dir / 'identity.json', {'worker': self.worker, 'architect': self.architect,
                                              'attempt': self.attempt, 'direct_read': self.read})
        base.until('the read result is in the worker conversation', 45, lambda: base.result(
            self.get('conversation', WORKER), self.read['text']))

    @property
    def session(self):
        return self.worker['session']

    def journal(self):
        pod = self.get('pod')
        if not pod or not pod.get('name'):
            raise base.Missing('the issue has no pod from which to read its launcher journal')
        journal = json.loads(base.kubectl('exec', pod['name'], '-c', 'roles', '--', 'cat',
                                         f'/legion/scratch/state/{WORKER}/agent/journal/state.json'))
        base.need(journal['conversation']['id'] == self.session, 'the journal belongs to another worker')
        return journal

    def after(self, floor, label, predicate):
        return base.until(label, 145, lambda: next((row for row in self.journal().get('ends', [])
            if base.epoch(row['at']) >= floor and predicate(row)), None), interval=1)

    def bound_end(self, label, predicate=lambda _: True):
        return self.after(self.read['asked'], label, lambda row: not row.get('unasked') and
                          any(launch.get('attempt') == self.attempt['id'] and
                              launch.get('launch') == self.worker['number'] for launch in row.get('launches', [])) and
                          predicate(row))

    def prompt_count(self, count, ended):
        prompts = self.task_questions(self.get('conversation', WORKER))
        if len(prompts) != count:
            return None
        prompt = prompts[-1]
        delta = prompt['at'] - base.epoch(ended['at'])
        base.need(-0.5 <= delta <= 5, f'launcher prompt {count} arrived {delta:.3f}s from the authentic end')
        base.need(prompt.get('name') != 'envoy-message', 'the task question arrived through Envoy')
        return prompt

    def task_questions(self, talk):
        return base.messages(talk, f'{QUESTION}`{self.read["key"]}`')

    def fetch_notice(self):
        arch = self.get('conversation', 'architect')
        return [row for row in base.messages(arch, NOTICE) if self.attempt['id'] in row['text']]

    def publications(self):
        return [row for row in self.get('published') if
                isinstance(row.get('payload'), dict) and
                self.attempt['id'] in row['payload'].get('reason', '') and
                NOTICE in row['payload'].get('reason', '')]

    def check_quiet(self, name, expect_prompts, expect_notices, after, since=None):
        start = base.epoch(after['at']) if since is None else since
        remaining = QUIET - (time.time() - start)
        if remaining > 0:
            time.sleep(remaining)
        worker = self.get('conversation', WORKER)
        architect = self.get('conversation', 'architect')
        publications = self.publications()
        evidence = {'worker': worker, 'architect': architect, 'publications': publications,
                    'launcher_end': after, 'quiet_since': start, 'through': time.time()}
        base.keep(self.dir / (name + '.json'), evidence)
        base.need(len(self.task_questions(worker)) == expect_prompts, f'{name}: wrong worker prompt count')
        heard = [row for row in base.messages(architect, NOTICE) if self.attempt['id'] in row['text']]
        base.need(len(heard) == expect_notices, f'{name}: wrong architect conversation count')
        base.need(len({row['key'] for row in publications}) == expect_notices, f'{name}: wrong published notice count')
        if expect_notices:
            base.need(all(row.get('key') and row['to'] == f'notifications.role.legion-acme-{self.issue.lower()}-architect'
                          for row in publications) and any(base.accepted(row) for row in publications),
                      f'{name}: no accepted publication to the current architect role')
            base.need(all(notice_targets_session(row['text'], self.architect) for row in heard),
                      f'{name}: transcript does not identify the current architect as recipient')

    def person_post(self, suffix, payload):
        return dispatch_person(f'agents/{self.session}/{suffix}', payload, 'POST')

    def send(self, text):
        sent_at = time.time()
        receipt = self.person_post('messages', {'body': text, 'delivery': 'steer'})
        base.keep(self.dir / f'message-{round(sent_at * 1000)}.json', {'at': sent_at, 'response': receipt, 'text': text})
        return sent_at, receipt

    def wait(self, number):
        marker = WAIT_MARK + str(number)
        def find():
            for row in self.get('work')['people']['waits']:
                task_wait = row.get('task_wait') or {}
                if (task_wait.get('waiting_on') == marker and task_wait.get('current') and
                    task_wait.get('session') == self.session and base.for_launch(task_wait, self.attempt, self.worker)):
                    return task_wait
        wait = base.until(f'open saved wait {marker}', 85, find)
        base.need(base.epoch(wait['wake_at']) > time.time() + QUIET, 'declared wait is already due in the observation window')
        return base.keep(self.dir / (f'wait-{number}.json'), wait)

    def model_release(self):
        (OUT / f'model-release-{self.issue}').touch()

    def replay(self):
        first = self.bound_end('first incomplete end after reading the assignment')
        base.need(first['reason'] == 'completed' and not first.get('silent') and not first.get('saved'),
                  'first end did not leave the original launch incomplete')
        self.ordinary_reason(first, 'end_turn')
        prompt = base.until('one immediate launcher prompt', 50, lambda: self.prompt_count(1, first),
                            failure=AssertionError)
        base.keep(self.dir / 'first-question.json', prompt)
        prompted = self.after(prompt['at'] - 0.5, 'the directly prompted turn really ended',
                              lambda row: row['number'] == first['number'] + 1)
        base.need(prompted['reason'] == 'completed' and not prompted.get('saved') and
                  (prompted.get('silent') or {}).get('attempt') == self.attempt['id'],
                  'the second completed turn did not escalate the original incomplete launch')
        second = base.until('second incomplete end reached the daemon', 100, lambda: next((row
            for row in base.wire('matrix-end') if row['session'] == self.session and row['phase'] == 'original'
            and row['end'].get('silent', {}).get('attempt') == self.attempt['id']), None))
        turn = second['end']['turn']
        base.need(second['end']['number'] == first['number'] + 1 and second['end']['reason'] == 'completed',
                  'the escalation is not the end of the directly prompted second turn')
        base.keep(self.dir / 'end-before-restart.json', second)
        ack = base.until('the daemon acknowledged the authentic end and its reply was lost', 55,
            lambda: next((row for row in base.wire('matrix-end-answer') if row['conn'] == second['conn'] and
                          row['id'] == second['id'] and row['dropped']), None))
        base.keep(self.dir / 'ack-dropped.json', ack)
        base.keep(self.dir / 'architect-before-restart.json', base.until('the architect read one escalation', 100,
                  self.fetch_notice, failure=AssertionError))
        base.need(len(self.fetch_notice()) == 1, 'duplicate notices appeared before the daemon restarted')
        claim = base.need(self.claim(self.session), 'the worker disappeared before the restart')
        before = base.keep(self.dir / 'daemon-before.json', self.get('daemon'))
        self.restart_needs_start = True
        base.stage('do', self.issue, 'daemon', 'stop', limit=300)
        base.stage('do', self.issue, 'daemon', 'start', limit=300)
        self.restart_needs_start = False
        after = base.keep(self.dir / 'daemon-after.json', self.get('daemon'))
        base.need(before['start'] and after['start'] and before['start'] != after['start'], 'daemon did not restart')
        (OUT / f'replay-release-{self.issue}').touch()
        replayed = base.until('launcher replays the original journal end after reconnect', 135, lambda: next((row
            for row in base.wire('matrix-end') if row['phase'] == 'replayed' and row['session'] == self.session
            and row['end']['turn'] == turn), None))
        base.keep(self.dir / 'end-after-restart.json', replayed)
        base.need(replayed['conn'] != second['conn'] and replayed['end'] == second['end'] and
                  replayed['generation'] == second['generation'], 'replay changed the recorded end or did not reconnect')
        base.keep(self.dir / 'ack-after-restart.json', base.until('new daemon acknowledged the replay', 60,
            lambda: next((row for row in base.wire('matrix-end-answer') if row['conn'] == replayed['conn'] and
                          row['id'] == replayed['id'] and not row.get('error') and not row['dropped']), None)))
        base.stable(claim, base.need(self.claim(self.session), 'worker did not survive daemon restart'), 'turn replay')
        self.check_quiet('after-replay', 1, 1, second['end'], since=replayed['at'])

    def saved_report(self):
        def pending():
            return next((report for report in self.get('saved')['reports'] if
                         base.for_launch(report, self.attempt, self.worker) and report['answer'] is None), None)
        saved = base.until('a report is saved on disk before its answer returns', 100, pending)
        base.keep(self.dir / 'saved-report.json', saved)
        initial = self.bound_end('the worker ends its reporting turn', lambda row: saved['key'] in row.get('saved', []))
        base.need(initial['reason'] == 'completed' and not initial.get('question') and not initial.get('silent'),
                  'launcher judged the reporting turn incomplete')
        base.keep(self.dir / 'saved-end-before-answer.json', initial)
        base.keep(self.dir / 'report-lost-answer-fault.json', base.until('the report reached the reply-loss fault', 80,
            lambda: [row for row in json.loads(base.stage('met', self.issue)) if row.get('requests', 0) > 0]))
        base.until('Dispatch committed the same attempt report', 85, lambda: self.reported(TASK))
        review = base.until('a separate reviewer has the dependent review launch', 140, lambda: self.launch('matrix-review'))
        base.need(review[1]['session'] != self.session, 'review did not launch on a separate session')
        base.keep(self.dir / 'active-review.json', review)
        base.keep(self.dir / 'held-review-request.json', base.until('the review worker is in a real model call', 90,
            lambda: [row for row in base.wire('matrix-model-held') if row.get('issue') == self.issue and row.get('slot') == 'reviewer']))
        base.need(self.launch('matrix-review')[0].get('report') is None, 'the reviewer already submitted a report')
        base.need(pending(), 'the report stopped waiting for its acknowledgment before the review was observed')
        self.check_quiet('pending-review', 0, 0, initial)
        base.stage('off', self.issue, 'dispatch')
        base.keep(self.dir / 'accepted-report.json', base.until('the report now has Dispatch’s final answer', 130,
            lambda: next((report for report in self.get('saved')['reports'] if report['key'] == saved['key'] and
                          report['answer'] is not None), None)))

    def waits(self):
        initial = self.bound_end('first wait-declaring turn completed')
        first_wait = self.wait(0)
        self.check_quiet('initial-open-wait', 0, 0, initial)
        sent, _ = self.send(WITHOUT + '-1')
        base.need(sent < base.epoch(first_wait['wake_at']), 'first message arrived after the wait deadline')
        without = self.after(sent, 'message turn ended without a new wait', lambda row:
                             row['reason'] == 'completed' and not row.get('saved'))
        base.keep(self.dir / 'first-question.json', base.until('one prompt after the wait ended without renewal', 50,
            lambda: self.prompt_count(1, without), failure=AssertionError))
        new_wait = self.wait(1)
        base.keep(self.dir / 'first-prompted-end.json', self.after(base.epoch(without['at']) + 0.001,
            'prompted turn ended with a new wait', lambda row: bool(row.get('saved'))))
        sent, _ = self.send(RENEW)
        base.need(sent < base.epoch(new_wait['wake_at']), 'second message arrived after the wait deadline')
        renewed = self.wait(2)
        renew_end = self.after(sent, 'message turn ended with a newly declared wait', lambda row: bool(row.get('saved')))
        self.check_quiet('renewed-wait', 1, 0, renew_end)
        sent, _ = self.send(WITHOUT + '-2')
        base.need(sent < base.epoch(renewed['wake_at']), 'third message arrived after the renewed wait deadline')
        ended = self.after(sent, 'message turn did not renew the wait', lambda row:
                           row['reason'] == 'completed' and not row.get('saved'))
        base.keep(self.dir / 'second-question.json', base.until('a second prompt only after a new wait', 50,
            lambda: self.prompt_count(2, ended), failure=AssertionError))
        second = self.after(base.epoch(ended['at']) + 0.001, 'second prompted turn ended incomplete',
                            lambda row: row['reason'] == 'completed')
        base.until('the escalated attempt appears in the architect conversation', 100, self.fetch_notice,
                   failure=AssertionError)
        self.check_quiet('after-second-prompt', 2, 1, second)

    def background(self):
        ended = self.bound_end('turn ended with its real undeclared background job')
        journal = base.keep(self.dir / 'background-journal.json', self.journal())
        running = [job for job in journal.get('held', []) if job.get('state') == 'runs' and 'sleep 140' in job.get('name', '')]
        if not running:
            raise base.Missing('the real Bash call did not leave a running job in the launcher journal')
        base.need(not ended.get('saved'), 'the initial background-job turn had a saved report or wait')
        prompt = base.until('the undeclared job still earns a prompt', 45, lambda: self.prompt_count(1, ended),
                            failure=AssertionError)
        base.keep(self.dir / 'job-question.json', prompt)
        base.need('background jobs of yours still run' in prompt['text'] and
                  any(job['name'] in prompt['text'] for job in running), 'launcher did not identify the still-running job')
        self.wait('job')
        self.check_quiet('after-background-prompt', 1, 0, ended)

    def held_turn(self):
        base.until('the real worker model call is held after its assignment read', 100,
                   lambda: [row for row in base.wire('matrix-model-held') if row.get('issue') == self.issue])
        return base.until('worker launcher journal shows an open turn', 35, lambda: self.journal().get('open'))

    def busy(self):
        opened = base.keep(self.dir / 'open-before-busy.json', self.held_turn())
        _, receipt = self.send(BUSY_MESSAGE)
        def busy_on_open_turn():
            current = self.journal().get('open') or {}
            return current if current.get('id') == opened['id'] and current.get('busy') else None
        held = base.keep(self.dir / 'open-with-busy.json', base.until('the launcher recorded busy on that same turn', 55,
                         busy_on_open_turn))
        if receipt.get('id'):
            msg = receipt['id']
            base.need(any(msg in entry for entry in held['busy']), 'busy was recorded for a different delivery')
        self.model_release()
        ended = self.bound_end('the busy turn ended normally', lambda row: row['turn'] == opened['id'])
        self.ordinary_reason(ended, 'end_turn')
        base.need(ended['reason'] == 'completed' and not ended.get('question') and not ended.get('silent'),
                  'busy turn was judged as silent')
        base.until('the worker actually sees the busy delivery', 75,
                   lambda: base.messages(self.get('conversation', WORKER), BUSY_MESSAGE))
        self.wait('busy')
        self.check_quiet('after-busy', 0, 0, ended)

    def stopped(self):
        opened = base.keep(self.dir / 'open-before-stop.json', self.held_turn())
        answer = self.person_post('interrupts', {'turn_id': opened['id']})
        base.keep(self.dir / 'stop-answer.json', answer)
        base.need(answer.get('outcome') == 'stopped' and answer.get('turn_id') == opened['id'],
                  'the stop did not apply to the exact held turn')
        self.model_release()
        ended = self.bound_end('the launcher recorded the stopped turn', lambda row: row['turn'] == opened['id'])
        base.need(ended['reason'] == 'stopped' and not ended.get('silent'), 'Stop did not produce an excluded turn end')
        self.check_quiet('after-stop', 0, 0, ended)

    def compaction(self):
        first = self.bound_end('a normal turn supplied an open wait before compaction')
        self.wait(0)
        sent, _ = self.send('/compact Keep the fixture task and its declared wait.')
        ended = self.after(sent, 'the actual worker launcher ended a compaction', lambda row: row.get('compaction'))
        base.need(ended['reason'] == 'completed' and ended['number'] == first['number'] + 1 and
                  not ended.get('silent'), 'compaction did not complete without escalation')
        self.check_quiet('after-compaction', 0, 0, ended)
        self.wait(0)

    def model_error(self):
        base.keep(self.dir / 'model-rejection.json', base.until('the model rejected the real post-read request', 90,
            lambda: [row for row in base.wire('matrix-model-error') if row.get('issue') == self.issue]))
        ended = self.bound_end('the launcher ended a failed model turn', lambda row: row['reason'] == 'failed')
        base.need(ended.get('error') and not ended.get('silent') and not ended.get('question'),
                  'failed model turn was judged as silent')
        self.check_quiet('after-model-error', 0, 0, ended)

    def ordinary_reason(self, ended, expected):
        pod = self.get('pod')['name']
        logs = base.kubectl('logs', pod, '-c', 'roles', '--timestamps')
        (self.dir / 'launcher.log').write_text(logs)
        when = base.epoch(ended['at'])
        reasons = re.findall(r'^(\S+) agent_end (\S+)$', logs, flags=re.MULTILINE)
        matching = [(at, reason) for at, reason in reasons if reason == expected and abs(base.epoch(at) - when) <= 2]
        if not matching:
            raise base.Missing(f'the launcher log did not identify {expected} at the worker end')
        base.keep(self.dir / 'ordinary-stop-reason.json', {
            'kind': expected, 'turn': ended['turn'], 'nearby_log_records': matching,
        })

    def max_tokens(self):
        base.keep(self.dir / 'provider-limit.json', base.until('the scripted model returned max_tokens', 90,
            lambda: [row for row in base.wire('matrix-model-token-limit') if row.get('issue') == self.issue and row.get('slot') == WORKER]))
        ended = self.bound_end('the launcher recorded the capped turn end')
        self.ordinary_reason(ended, 'max_tokens')
        base.need(ended['reason'] == 'completed', 'token limit was not interpreted as an ordinary ending')
        base.keep(self.dir / 'token-limit-question.json', base.until('one immediate prompt after the token limit', 45,
            lambda: self.prompt_count(1, ended), failure=AssertionError))


def stopped_team_notices(publications, issue, session, task):
    recipients = {f'notifications.role.legion-acme-{issue.lower()}-architect',
                  f'notifications.agent.{session}'}
    identity = f'{task["key"]} ({task["issue"]}, attempt {task["attempt"]}, launch {task["launch"]})'
    return [row for row in publications if row.get('to') in recipients and
            identity in (row.get('payload') or {}).get('reason', '') and
            NOTICE in (row.get('payload') or {}).get('reason', '')]


class Takeover(Arm):
    def __init__(self):
        super().__init__('takeover')
        self.plan.write_text(':::plan_task{#team-work size="1" role="reviewer" agent="reviewer" merges="false"}\n'
                             'Stay available while the architect runs the fixture.\n:::\n')
        self.source = base.Case('takeover-source',
            base.block('local-work', WORKER, 'Declare a wait before the person stops the local team.') +
            base.block(TASK, WORKER, 'Read this task after the executing team takes it.'))

    def start(self):
        source = self.source
        source.create()
        take = rf'^POST /api/v2/issues/{source.issue}/tasks/[^?]*{TASK}[^?]*/take([?]|$)'
        base.stage('on', source.issue, 'dispatch', 'status:503', '--from', 'daemon', '--match', take,
                   '--body', rf'"team_issue"\s*:\s*"{source.issue}"')
        atomic_json(OUT / 'matrix-steps.json', {
            'architect': [{'bash': f'dispatch plan register --issue {source.issue} --document plan-md --version 1',
                           'timeout': 120}, {'say': 'The source plan is registered.'}],
            WORKER: [{'bash': 'dispatch task start', 'timeout': 90}, wait_step('local'), {'say': 'The local wait is open.'}],
            'anyone': [{'say': 'No further fixture work is due.'}],
        })
        source.run_cli('start')
        base.keep(source.dir / 'selected.json', base.until('source selects the supplied plan', 360, source.selected))
        old_architect = base.until('source architect is active', 80, lambda: architect_session(source))
        self.source_architect = old_architect
        _, local = base.until('source has a distinct local worker', 360, lambda: source.launch('local-work'))
        base.keep(source.dir / 'local-launch.json', local)
        base.keep(source.dir / 'local-claim.json', base.until('the source local worker is still running', 100,
            lambda: source.claim(local['session'])))
        base.keep(source.dir / 'local-take-refused.json', base.until('the source local take hit the scoped fault', 85,
            lambda: [row for row in json.loads(base.stage('met', source.issue)) if row.get('requests', 0) > 0]))
        base.keep(source.dir / 'architect-before-stop.json', source.get('conversation', 'architect'))
        prior = dispatch_person(f'issues/{source.issue}')
        self.create()
        atomic_json(OUT / 'matrix-control.json', {
            'issue': self.issue, 'arm': self.arm, 'marker': base.marker(TASK),
        })
        atomic_json(OUT / 'matrix-steps.json', {
            'architect': [
                {'bash': f'dispatch plan register --issue {self.issue} --document plan-md --version 1',
                 'timeout': 120},
                {'bash': f'dispatch task take --issue {source.issue} --task {TASK}', 'timeout': 100},
                {'say': 'The executing team took the fixture task.'},
            ],
            WORKER: worker_steps('replay'),
            'reviewer': [{'bash': 'dispatch task start', 'timeout': 90}, wait_step('home'), {'say': 'The team wait is open.'}],
            'anyone': [{'say': 'No further fixture work is due.'}],
        })
        self.run_cli('start')
        self.architect = base.until('current team architect is active', 360, lambda: architect_session(self))
        base.need(self.architect != old_architect, 'the fixture used the same architect on both teams')
        with manifest(source):
            def outside_launch():
                for attempt in source.get('work')['attempts']:
                    if base.names(attempt['task_key'], TASK) and attempt.get('team_issue') == self.issue and attempt.get('current'):
                        if attempt['launches'] and attempt['launches'][0].get('session'):
                            base.need(len(attempt['launches']) == 1, 'the outside worker was launched more than once')
                            return attempt, attempt['launches'][0]
            self.attempt, self.worker = base.until('Dispatch grants and binds the taken task to the other team', 360,
                                                   outside_launch)
        self.read_assignment(source.issue)
        opened = base.keep(self.dir / 'held-outside-turn.json', self.held_turn())
        before = base.keep(self.dir / 'outside-claim-before-stop.json',
                           base.need(self.claim(self.session), 'the executing team does not hold the outside worker claim'))
        base.need(before.get('issue') == self.issue and before.get('inTurn'), 'outside worker not in the held turn')
        old = dispatch_person(f'issues/{source.issue}')
        base.need(prior['status'] == old['status'] == 'in_progress', 'source was not admitted before the handover')
        stopped = dispatch_person(f'issues/{source.issue}', {
            'status': 'backlog', 'expected_sequence': old['last_seq'],
        }, 'PATCH')
        base.keep(source.dir / 'backlog-response.json', stopped)
        base.need(dispatch_person(f'issues/{source.issue}')['status'] == 'backlog', 'source did not move to Backlog')
        with manifest(source):
            base.until('the original local worker and architect are gone', 150, lambda: not any(
                row.get('session') in (local['session'], old_architect) and not row.get('processGone')
                for row in source.claims()))
            base.keep(source.dir / 'claims-after-stop.json', source.claims())
        base.stable(before, base.need(self.claim(self.session), 'outside worker disappeared at the source stop'),
                    'stopping the source team')
        base.need((self.journal().get('open') or {}).get('id') == opened['id'],
                  'the original outside turn did not remain open through the local stop')
        self.model_release()

    def observe(self):
        first = self.bound_end('the outside worker ended its original read turn')
        base.keep(self.dir / 'outside-worker-question.json', base.until('its launcher asks once', 50,
            lambda: self.prompt_count(1, first), failure=AssertionError))
        second = self.after(base.epoch(first['at']) + 0.001, 'the prompted outside turn ends', lambda row:
                            row['number'] == first['number'] + 1 and row['reason'] == 'completed')
        base.until('only the executing architect reads the outside escalation', 100, self.fetch_notice,
                   failure=AssertionError)
        self.check_quiet('outside-escalation', 1, 1, second)
        with manifest(self.source):
            wrong = stopped_team_notices(self.source.get('published'), self.source.issue,
                                        self.source_architect, self.read)
            base.keep(self.source.dir / 'notices-to-stopped-team.json', wrong)
            base.need(not wrong, 'the stopped source team was sent a silence escalation')

    def capture(self):
        try:
            super().capture()
        finally:
            if self.source.issue:
                with manifest(self.source):
                    self.source.capture()


def main():
    base.guard()
    pins = json.loads((OUT / 'matrix-inputs.json').read_text())
    addresses = json.loads(Path(os.environ['AGENT_SYSTEM']).read_text())
    runner = base.command('git', 'rev-parse', 'HEAD').strip()
    programs = Path('/work/binaries/commit').read_text().strip()
    base.keep(OUT / 'matrix-revisions.json', {
        'runner_git_head': runner,
        'program_archive_commit': programs,
        'agent_system_program_commit': addresses['commit'],
    })
    base.need(runner == pins['runner_commit'], 'the archived runner checkout disagrees with its pin')
    base.need(programs == addresses['commit'] == pins['program_commit'],
              'the launched fixture and extracted program bundle disagree with the selected program commit')
    settings = Path('/work/silence-settings.yaml').read_text()
    roles = ', '.join(pins['acp_roles'])
    base.need(f'acp_roles: [{roles}]\n' in settings, 'the startup settings omit the matrix ACP roles')
    base.keep(OUT / 'matrix-roles.json', {'startup_settings': settings, 'acp_roles': pins['acp_roles']})
    allowed = {
        'replay': Arm.replay, 'saved-report': Arm.saved_report, 'waits': Arm.waits,
        'background': Arm.background, 'busy': Arm.busy, 'compaction': Arm.compaction,
        'model-error': Arm.model_error, 'stopped': Arm.stopped, 'max-tokens': Arm.max_tokens,
        'takeover': Takeover.observe,
    }
    requested = os.environ['SILENCE_MATRIX_ARMS'].split()
    if not requested or len(set(requested)) != len(requested) or not set(requested) <= allowed.keys():
        raise SystemExit('select one or more distinct named matrix arms')
    base.say(f'scratch matrix runner {runner}, programs {programs}, requested ACP roles {roles}')
    outcomes = {}
    for name in requested:
        case = Takeover() if name == 'takeover' else Arm(name)
        code, reason = 'RAN', 'all observations hold'
        try:
            case.start()
            allowed[name](case)
        except AssertionError as error:
            code, reason = 'FAIL', str(error)
        except (base.Missing, ValueError, KeyError, OSError, subprocess.TimeoutExpired) as error:
            code, reason = 'BLOCKED', str(error)
        except Exception as error:
            code, reason = 'BLOCKED', str(error)
            traceback.print_exc()
        finally:
            if case.issue:
                case.model_release()
            if case.issue or isinstance(case, Takeover):
                try:
                    case.capture()
                except (base.Missing, ValueError, KeyError, OSError, subprocess.TimeoutExpired) as error:
                    if code == 'RAN':
                        code = 'BLOCKED'
                    reason += f'. Cleanup or evidence collection failed ({error})'
                    outcomes[name] = {'status': code, 'detail': reason, 'issue': case.issue}
                    base.keep(OUT / 'matrix-results.json', outcomes)
                    base.say(f'{name} {code} {reason}')
                    return 1 if any(row['status'] == 'FAIL' for row in outcomes.values()) else 2
        outcomes[name] = {'status': code, 'detail': reason, 'issue': case.issue}
        base.keep(OUT / 'matrix-results.json', outcomes)
        base.say(f'{name} {code} {reason}')
    return 1 if any(row['status'] == 'FAIL' for row in outcomes.values()) else 2 if any(
        row['status'] != 'RAN' for row in outcomes.values()) else 0


if __name__ == '__main__':
    raise SystemExit(main())
