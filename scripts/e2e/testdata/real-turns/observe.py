#!/usr/bin/env python3
import json
import os
import re
import shutil
import subprocess
import time
import traceback
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import urlsplit


OUT = Path('/work/out/case')
ROOT = Path('/work/src')
RUNNER = ROOT / 'scripts/e2e/staging-run.ts'
ISSUE = re.compile(r'ACME-[1-9][0-9]*\Z')
WAIT_MARK = 'silence-live/willow-deadline'
BEGIN = 'A task of yours waits, and you have not started it.'
FORMER_SILENCE_SECONDS = 30 * 60


class Missing(Exception):
    pass


def need(value, why):
    if not value:
        raise AssertionError(why)
    return value


def say(text):
    print(datetime.now(timezone.utc).isoformat(timespec='seconds'), text, flush=True)


def keep(path, obj):
    path.write_text(json.dumps(obj, indent=2) + '\n')
    return obj


def command(*args, limit=70, stdin=None, environment=None):
    with (OUT / 'commands.log').open('a') as log:
        print(time.time(), list(map(str, args)), file=log, flush=True)
        run = subprocess.run(args, cwd=ROOT, stdout=subprocess.PIPE, stderr=log,
                             text=True, timeout=limit, check=False, input=stdin, env=environment)
    if run.returncode:
        raise Missing(f'{args[0]} returned {run.returncode} for {args[1:5]}')
    return run.stdout


def read(*args, limit=70):
    return json.loads(command(*args, limit=limit))


def until(label, seconds, poll, interval=3, failure=Missing):
    deadline = time.monotonic() + seconds
    why = ''
    while time.monotonic() < deadline:
        try:
            result = poll()
            if result:
                return result
        except (Missing, json.JSONDecodeError, subprocess.TimeoutExpired) as error:
            why = str(error)
        time.sleep(interval)
    raise failure(f'{label} was not observed within {seconds}s' + (f' ({why})' if why else ''))


def guard():
    if os.environ.get('STAGING_RUN_TARGET') != 'scratch':
        raise Missing('the standard runner did not select the scratch target')
    address_file = Path(os.environ['AGENT_SYSTEM']).resolve()
    if address_file.parent.parent != Path('/work/tmp/system') or address_file.name != 'addresses.json':
        raise Missing('the case requires the job-owned agent-system addresses file')
    system = json.loads(address_file.read_text())
    if (os.environ.get('AGENT_STAGING') != str(ROOT / 'scripts/e2e/agent-staging.ts') or
        os.environ.get('AGENT_STAGING_CONTEXT') != 'kind-agent-system' or
        os.environ.get('AGENT_STAGING_NAMESPACE') != 'legion' or
        os.environ.get('STAGING_RUN_PROJECT') != 'ACME' or
        os.environ.get('STAGING_RUN_REPOSITORY') != 'acme/widgets' or
        shutil.which('kubectl') != system['kubernetes']['kubectl']):
        raise Missing('the command did not inherit the one-node fixture routes')
    for key in ('STAGING_RUN_DISPATCH_URL', 'STAGING_RUN_GITHUB_URL'):
        url = urlsplit(os.environ[key])
        if url.scheme != 'http' or url.hostname != '127.0.0.1':
            raise Missing(f'{key} must be a loopback HTTP origin')


def stage(*args, limit=70):
    return command('bun', os.environ['AGENT_STAGING'], *args, limit=limit)


def kubectl(*args):
    return command('kubectl', '--context', 'kind-agent-system', '-n', 'legion', *args)


def wire(kind):
    path = OUT / 'wire.jsonl'
    if not path.exists():
        return []
    text = path.read_text()
    rows = [json.loads(line) for line in text.split('\n')[:-1]]
    return [row for row in rows if row['kind'] == kind]


def epoch(at):
    return datetime.fromisoformat(at.replace('Z', '+00:00')).timestamp()


def names(key, task):
    label = key.rsplit('#', 1)[-1].split('@', 1)[0]
    return label in (task, 'b-' + task) or key.endswith('/' + task)


def for_launch(row, attempt, launch):
    return row.get('attempt') == attempt['id'] and row.get('launch') == launch['number']

def bound(attempt, launch, text=None):
    return next((row for row in reversed(wire('dispatch-binding'))
                 if for_launch(row, attempt, launch) and row.get('session') == launch['session'] and
                 row.get('binding') and accepted(row) and (text is None or row.get('text') == text)), None)


def result(tool_rows, text):
    return [row for row in tool_rows if row['kind'] == 'result' and text.rstrip() in row['text']]


def messages(rows, part):
    return [row for row in rows if row['kind'] == 'message' and part in row['text']]


def marker(task):
    return f'SILENCE-LIVE-INSTRUCTIONS-{task.upper()}'


def block(task, worker, words, needs=None):
    prereq = f' needs="dispatch://{{{{ISSUE}}}}/artifact/plan-md#b-{needs}"' if needs else ''
    return (f':::plan_task{{#{task}{prereq} size="2" role="planner" agent="{worker}"}}\n'
            f'{marker(task)}\n\n{words}\n:::\n\n')


LEGACY_REPORT = ('Use the Legion tool with op `handoff_complete`, phase `planning`, the `task_report` '
                 'object from this assignment and summary `The fixture note is ready.`. Then end the turn. '
                 'Change no files and write no plan.')
NATIVE_REPORT = ('Run `dispatch report --body \'{"summary":"The fixture note is ready."}\'` once. '
                 'Then end the turn. Change no files and write no plan.')


class Case:
    def __init__(self, label, plan):
        self.label = label
        self.dir = OUT / label
        self.dir.mkdir()
        self.run = self.dir / 'run'
        self.issue = None
        self.restart_needs_start = False
        self.plan = self.dir / 'plan.md'
        self.plan.write_text(plan)
        self.spec = self.dir / 'spec.md'
        self.spec.write_text(
            '# Scratch observation of task delivery\n\n'
            'The issue architect must register exactly version 1 of the supplied plan as soon as the issue starts. '
            'Use the architect’s plan registration route with the version of the attached plan. '
            'The dependencies in that plan assign each next task. Do not edit or replace the plan. '
            'Do not send any message to the workers or a person. The pauses are part of this observation. '
            'After registering the plan, end the turn. On later wakes, end the turn without changing the issue. '
            'The operator ends the observation. No repository changes are needed.\n')

    def run_cli(self, *args, limit=100):
        return command('bun', RUNNER, *args, '--run-dir', self.run, limit=limit)

    def create(self):
        self.run_cli('create', '--case', self.label, '--spec-file', self.spec)
        manifest = json.loads((self.run / 'manifest.json').read_text())
        self.issue = manifest['issue']
        target = manifest['target']
        if (not ISSUE.fullmatch(self.issue) or target['mode'] != 'scratch' or
            target['dispatch'] != os.environ['STAGING_RUN_DISPATCH_URL'] or target['project'] != 'ACME'):
            self.issue = None
            raise Missing('the manifest did not bind this case to a fixture issue')
        text = self.plan.read_text().replace('{{ISSUE}}', self.issue)
        reply = command('curl', '-fsS', '--max-time', '15', '-H',
                        'X-Dispatch-User: ' + os.environ['STAGING_RUN_PERSON'], '--json', '@-',
                        target['dispatch'] + '/api/v2/markdown-round-trips',
                        stdin=json.dumps({'markdown': text, 'new_document': True}))
        round_trip = keep(self.dir / 'plan-round-trip.json', json.loads(reply))
        canonical = self.dir / 'plan-canonical.md'
        canonical.write_text(need(round_trip.get('markdown'), 'Dispatch returned no canonical plan'))
        env = dict(os.environ, DISPATCH_TOKEN=os.environ['STAGING_RUN_SCRATCH_TOKEN'],
                   DISPATCH_SESSION_ID='staging-run-probe', DISPATCH_HOST='omp',
                   DISPATCH_URL=target['dispatch'], ENVOY_CONFIG_FILE=str(self.run / '.no-default-envoy-config'))
        env.pop('AGENT_SECRETS_URL', None)
        command(os.environ['STAGING_RUN_DISPATCH_BIN'], 'artifact', '--issue', self.issue,
                '--name', 'plan.md', '--content-file', canonical, environment=env)
        os.environ['STAGING_RUN_MANIFEST'] = str(self.run / 'manifest.json')
        say(f'{self.label} uses {self.issue}')

    def get(self, what, *args):
        return json.loads(stage('read', self.issue, what, *args))

    def snapshot(self, label, worker=None):
        folder = self.dir / label
        folder.mkdir(exist_ok=True)
        for what in ('work', 'pod', 'agents', 'daemon', 'sent', 'published', 'log', 'saved'):
            try:
                keep(folder / (what + '.json'), self.get(what))
            except (Missing, json.JSONDecodeError, subprocess.TimeoutExpired) as error:
                (folder / (what + '.error')).write_text(str(error) + '\n')
        for slot in filter(None, ('architect', worker)):
            try:
                keep(folder / (slot + '.json'), self.get('conversation', slot))
            except (Missing, json.JSONDecodeError, subprocess.TimeoutExpired) as error:
                (folder / (slot + '.error')).write_text(str(error) + '\n')

    def capture(self):
        if not self.issue:
            return
        try:
            if self.restart_needs_start:
                stage('do', self.issue, 'daemon', 'start', limit=650)
            self.snapshot('final')
            work = self.get('work')
            sessions = {launch['session'] for attempt in work['attempts'] for launch in attempt['launches']
                        if launch.get('session')}
            sessions.update(c['session'] for c in self.claims() if c.get('session'))
            self.run_cli('capture', '--label', 'end', *[word for sid in sorted(sessions)
                                                         for word in ('--session', sid)], limit=180)
        except (Missing, json.JSONDecodeError, subprocess.TimeoutExpired) as error:
            say(f'{self.label} capture: {error}')
        finally:
            try:
                stage('off', self.issue)
            finally:
                self.run_cli('cleanup', '--abort', limit=180)

    def claims(self):
        return json.loads(kubectl('exec', 'deployment/legion-daemon', '--', 'legion', 'claims', 'list',
                                  '--json', '--issue', self.issue, '--config', '/etc/legion-config/legion.yaml',
                                  '--operator-token-file', '/etc/legion/operator-token'))['claims']

    def claim(self, session):
        return next((row for row in self.claims() if row['session'] == session), None)

    def selected(self):
        work = self.get('work')
        plan = work.get('plan') or {}
        return plan if plan.get('version') == 1 and plan.get('source') == 'owner' else None

    def launch(self, task):
        work = self.get('work')
        attempts = [row for row in work['attempts'] if names(row['task_key'], task)]
        if not attempts or not attempts[0]['launches'] or not attempts[0]['launches'][0].get('session'):
            return None
        need(len(attempts) == 1 and len(attempts[0]['launches']) == 1, f'{task} has repeated attempts or launches')
        return attempts[0], attempts[0]['launches'][0]

    def reported(self, task):
        found = self.launch(task)
        return found if found and found[0].get('report') else None

    def tell(self, task, slot):
        return until(f'{slot} sees original instructions for {task}', 420,
                     lambda: messages(self.get('conversation', slot), marker(task)))


def stable(before, after, what):
    def identity(claim):
        locator = claim.get('locator') or {}
        return (claim['token'], claim['session'], claim['generation'], locator.get('incarnation'),
                (locator.get('sandbox') or {}).get('podUid'))
    need(identity(before) == identity(after) and identity(before)[-1],
         f'{what} changed the claim, session, generation or pod')


def worker_pids(claim, agents):
    matches = [row for row in agents if claim['token'].endswith('-' + row['agent']) and
               row['role'] == claim['role'] and row['generation'] == claim['generation']]
    need(len(matches) == 1 and matches[0]['pids'], 'no unique worker process for the recorded claim')
    return sorted(matches[0]['pids'])


def pending_idle(case, prompt, launch):
    claim = case.claim(launch['session'])
    pending = (claim or {}).get('pending') or {}
    if (claim and not claim['inTurn'] and claim.get('lastTurnEnd') and
        pending.get('id') == prompt['delivery'] and pending.get('confirmedAt') is None and
        not messages(case.get('conversation', 'cedar'), marker('cedar-next'))):
        return claim
    return None


def waiting(case, attempt, launch):
    for row in case.get('work')['people']['waits']:
        wait = row.get('task_wait')
        if wait and for_launch(wait, attempt, launch) and wait.get('waiting_on') == WAIT_MARK:
            return wait
    return None


def legacy():
    wake_words = ('In the first turn, run `date -u -d "+2 hours" +%FT%TZ` and call the Legion tool '
                  f'with op `declare_wait`, waiting_on `{WAIT_MARK}`, and that timestamp as wake_at. '
                  'End the turn with no report. On the actual deadline wake, write the fixture report. ')
    case = Case('legacy-plugin',
                block('willow-first', 'willow', wake_words + LEGACY_REPORT) +
                block('willow-next', 'willow', LEGACY_REPORT, 'willow-first') +
                block('cedar-first', 'cedar', LEGACY_REPORT) +
                block('cedar-next', 'cedar', LEGACY_REPORT, 'cedar-first'))
    try:
        case.create()
        keep(OUT / 'drop.json', {'issue': case.issue, 'marker': marker('cedar-next')})
        case.run_cli('start')
        keep(case.dir / 'selected.json', until('the architect selected supplied version 1', 600, case.selected))
        willow_attempt, willow = until('Willow’s first bound launch', 700, lambda: case.launch('willow-first'))
        cedar_attempt, cedar = until('Cedar’s first bound launch', 700, lambda: case.reported('cedar-first'))
        need(willow['session'] != cedar['session'], 'the first two tasks used the same session')
        for task, slot, attempt, launch in [('willow-first', 'willow', willow_attempt, willow),
                                            ('cedar-first', 'cedar', cedar_attempt, cedar)]:
            origin = until('the real worker stream sent the first task', 90, lambda: next((row for row in
                wire('stream-prompt') if for_launch(row['task'], attempt, launch) and
                not row['drop'] and marker(task) in row['text']), None))
            seen = case.tell(task, slot)
            need(any(origin['text'].rstrip() in row['text'] for row in seen), f'{task} was not in its initial prompt')
            keep(case.dir / (task + '-prompt.json'), {'stream': origin, 'conversation': seen})
        wait = keep(case.dir / 'declared-wait.json', until('Willow’s actual declared wait', 420,
                     lambda: waiting(case, willow_attempt, willow)))
        due = epoch(wait['wake_at'])
        need(wait['current'] and wait['session'] == willow['session'] and
             7150 <= due - epoch(wait['declared_at']) <= 7220, 'Willow did not declare an open two-hour wait')
        pending_attempt, pending_launch = until('the next attempt was authorized and bound to Cedar', 420,
                                                lambda: case.launch('cedar-next'))
        need(pending_launch['session'] == cedar['session'] and not pending_launch['retired'],
             'Cedar did not keep its session for the authorized next launch')
        prompt = until('the relay dropped the authorized next stream prompt', 100, lambda: next((row for row in
            wire('stream-prompt') if row['drop'] and for_launch(row['task'], pending_attempt, pending_launch)), None))
        confirmed = need(bound(pending_attempt, pending_launch), 'Dispatch did not confirm Cedar’s exact next launch')
        need(prompt['delivery'] == confirmed['binding'] and confirmed['at'] <= prompt['at'],
             'the dropped prompt did not carry the authorized binding')
        keep(case.dir / 'cedar-authorization.json', confirmed)
        before = keep(case.dir / 'cedar-pending-idle.json', until('Cedar between turns with the drop still pending', 240,
                      lambda: pending_idle(case, prompt, pending_launch)))
        keep(case.dir / 'cedar-before-recovery.json', case.get('conversation', 'cedar'))
        process_before = keep(case.dir / 'cedar-agents-before.json', case.get('agents'))
        boot = keep(case.dir / 'daemon-before-plugin.json', case.get('daemon'))
        cutoff = epoch(before['lastTurnEnd']) + FORMER_SILENCE_SECONDS
        keep(case.dir / 'former-silence-deadline.json', {
            'lastTurnEnd': before['lastTurnEnd'], 'cutoff': cutoff, 'originalDelivery': prompt['delivery'],
        })

        def sent_to_cedar():
            return [row for row in wire('stream-prompt') if row.get('delivery') == prompt['delivery'] or
                    (row.get('task') or {}).get('task') == pending_attempt['task_key']]

        recovery_error = None
        try:
            answer = until('Cedar plugin got a response to its own task request', max(900, cutoff - time.time() + 90),
                           lambda: next((row for row in wire('claim-http')
                                         if row['path'] == '/legion/v1/claims/task' and
                                         row.get('session') == cedar['session'] and
                                         row.get('delivery') == prompt['delivery'] and
                                         not row.get('authorization') and row['asked'] >= prompt['at']), None),
                           failure=AssertionError)
            keep(case.dir / 'cedar-plugin-reply.json', answer)
            need(answer['status'] == 200 and answer['task'] == prompt['text'] and answer['claim'] == before['token'],
                 'the plugin did not get the exact stored delivery and text')
            need(any(row.get('delivery') == prompt['delivery'] and row.get('session') == cedar['session']
                     for row in wire('relay-plugin-recovered')),
                 'the relay did not observe recovery of its original dropped key')
            daemon_log = kubectl('logs', 'deployment/legion-daemon')
            (case.dir / 'daemon-plugin-recovery.log').write_text(daemon_log)
            decisions = [row for line in daemon_log.splitlines() if line.startswith('{')
                         and (row := json.loads(line)).get('msg') == "api: answered a claim's ask for its task"
                         and row.get('session') == cedar['session'] and row.get('delivery') == prompt['delivery']]
            need(any(row.get('rule') == 'D3' for row in decisions), 'the daemon did not identify the answer as its stored task')
            heard = case.tell('cedar-next', 'cedar')
            starts = [row for row in heard if row['at'] >= answer['asked'] and answer['task'].rstrip() in row['text']]
            need(starts, 'the conversation did not take its next work from the plugin answer')
            need(all(row['drop'] for row in sent_to_cedar() if row['at'] <= starts[0]['at']),
                 'a stream send reached Cedar before its recovered work')
            keep(case.dir / 'cedar-next-prompt.json', heard)
            until('the next assignment was reported by Cedar', 600, lambda: case.reported('cedar-next'))
            after = need(case.claim(cedar['session']), 'Cedar disappeared after its next assignment')
            stable(before, after, 'plugin recovery')
            process_after = keep(case.dir / 'cedar-agents-after.json', case.get('agents'))

            need(worker_pids(before, process_before) == worker_pids(after, process_after),
                 'Cedar’s process restarted')
            need(case.get('daemon')['start'] == boot['start'], 'plugin recovery used a different daemon process')
            case.snapshot('plugin-recovery', 'cedar')
            say('Cedar recovered the dropped assignment on its original session; Willow waits for its deadline')
        except (AssertionError, Missing) as error:
            recovery_error = error
            keep(case.dir / 'cedar-recovery-error.json', {'error': str(error)})
            say(f'Cedar recovery failed: {error}. Willow continues its two-hour wait')

        def near_deadline():
            now = time.time()
            current = waiting(case, willow_attempt, willow)
            if current and current.get('ended_at'):
                need(epoch(current['ended_at']) >= due, 'Willow’s wait ended before its deadline')
            talk = case.get('conversation', 'willow')
            early = [row for row in talk if row['kind'] == 'message' and
                     epoch(wait['declared_at']) + 1 < (row['at'] or 0) < due]
            need(not early, 'Willow received a new prompt during its uninterrupted wait')
            if now >= due:
                return talk
            return None

        keep(case.dir / 'willow-deadline-conversation.json', until('the two-hour wait deadline',
             max(1, due - time.time() + 90), near_deadline, interval=30))
        ended = keep(case.dir / 'ended-wait.json', until('Dispatch saved the end of Willow’s wait', 240,
                     lambda: (row if (row := waiting(case, willow_attempt, willow)) and row.get('ended_at') else None)))
        need(ended['id'] == wait['id'] and ended['end_reason'] == 'deadline' and epoch(ended['ended_at']) >= due,
             'Dispatch did not end Willow’s original wait at its deadline')
        _, next_willow = until('Willow’s next authorized launch after its report', 600, lambda: case.launch('willow-next'))
        need(next_willow['session'] == willow['session'], 'Willow did not keep its original session for the next assignment')
        keep(case.dir / 'willow-next-prompt.json', case.tell('willow-next', 'willow'))
        until('Willow reported its next assignment', 420, lambda: case.reported('willow-next'))
        case.snapshot('after-wait', 'willow')
        sends = keep(case.dir / 'cedar-stream-attempts.json', sent_to_cedar())
        need(time.time() > cutoff, 'the run ended before the former silence deadline')
        need(all(row['delivery'] == prompt['delivery'] for row in sends),
             'the daemon sent Cedar’s outstanding assignment under a new key')
        need(all(row['at'] < cutoff for row in sends),
             'the daemon sent Cedar’s assignment after the former silence deadline')
        if recovery_error:
            raise recovery_error
        say('PASS same-process plugin recovery and two-hour declared wait')
    finally:
        case.capture()


def notices(case, task, kind):
    rows = wire('envoy-acceptance') if kind == 'wire' else case.get('published')
    return [row for row in rows if isinstance(row.get('payload'), dict) and
            row['payload'].get('kind') == 'task-waiting' and row['payload'].get('issue') == case.issue and
            names(row['payload'].get('task', ''), task)]


def accepted(row):
    return isinstance(row.get('status'), int) and 200 <= row['status'] < 300


def converted(mode):
    unread = mode == 'unread'
    first_words = ''
    if unread:
        first_words = ('When the next task notice for `native-next` reaches you, say the single word `Seen` '
                        'and end that turn without reading the task. On the launcher’s direct request to start '
                        'it, run `dispatch task start` once and follow the assignment. This is a fixture observation. ')
    case = Case('converted-' + mode,
                block('native-first', 'cedar', first_words + NATIVE_REPORT) +
                block('native-next', 'cedar', NATIVE_REPORT, 'native-first'))
    try:
        case.create()
        if not unread:
            fault = 'status:503' if mode == 'refused' else 'lose-answer'
            stage('on', case.issue, 'envoy', fault, '--from', 'daemon', '--body',
                  'task-waiting.*#(?:b-)?native-next|#(?:b-)?native-next.*task-waiting')
            # Keep the notice unread at Dispatch across the restart. The real model runs when this hold ends.
            stage('on', case.issue, 'model', 'hold', '--from', 'pod', '--body',
                  f'A task of {case.issue} waits for you: [^"\\n]*#(?:b-)?native-next')
        case.run_cli('start')
        keep(case.dir / 'selected.json', until('the architect registered the supplied plan', 600, case.selected))
        first_attempt, first = until('converted first task reported', 900, lambda: case.reported('native-first'))
        first_reads = [row for row in wire('dispatch-task-read') if accepted(row) and for_launch(row, first_attempt, first)]
        need(len(first_reads) == 1 and marker('native-first') in first_reads[0]['text'],
             'the first converted assignment had no single exact direct read')
        first_talk = case.get('conversation', 'cedar')
        need(result(first_talk, first_reads[0]['text']), 'the first task read did not reach the session')
        first_notice = f"attempt {first_attempt['id']}, launch {first['number']}."
        keep(case.dir / 'first-notice.json', need(messages(first_talk, first_notice), 'the first notice is absent'))
        keep(case.dir / 'first-task-read.json', first_reads[0])
        attempt, launch = until('converted next task bound to its live session', 450, lambda: case.launch('native-next'))
        need(launch['session'] == first['session'], 'the converted task opened a new session')
        before = keep(case.dir / 'claim-before.json', until('the converted worker claim is present', 100, lambda: case.claim(launch['session'])))
        if not unread:
            dropped = until('the first matching publication met the Envoy fault', 120, lambda:
                 (rows if (rows := notices(case, 'native-next', 'proxy')) and json.loads(stage('met', case.issue))[0]['requests'] >= 1 else None), interval=1)
            need(len({row['key'] for row in dropped}) == 1 and dropped[0]['key'], 'the fault met more than one publication identity')
            key = dropped[0]['key']
            need(all(for_launch(row['payload'], attempt, launch) and row['to'] == launch['session'] for row in dropped),
                 'the matched publication was not the current next launch of Cedar')
            if mode == 'lost-ack':
                first_accept = until('Envoy accepted the original before its response was lost', 40, lambda:
                     next((row for row in notices(case, 'native-next', 'wire') if accepted(row) and not row.get('duplicate')), None), interval=1)
                keep(case.dir / 'accepted-before-restart.json', first_accept)
            else:
                need(not notices(case, 'native-next', 'wire'), 'the refused first publication reached Envoy')
            need(not any(for_launch(row, attempt, launch) and accepted(row) for row in wire('dispatch-task-read')),
                 'the read completed before the daemon restart could test the pending notice')
            keep(case.dir / 'fault-before-restart.json', json.loads(stage('met', case.issue)))
            keep(case.dir / 'publication-before-restart.json', dropped)
            old_boot = keep(case.dir / 'daemon-before.json', case.get('daemon'))
            (case.dir / 'daemon-before.log').write_text(kubectl('logs', 'deployment/legion-daemon'))
            case.restart_needs_start = True
            stage('do', case.issue, 'daemon', 'stop', limit=650)
            stage('off', case.issue, 'envoy')
            started = time.time()
            stage('do', case.issue, 'daemon', 'start', limit=650)
            case.restart_needs_start = False
            new_boot = keep(case.dir / 'daemon-after.json', case.get('daemon'))
            need(old_boot['start'] and new_boot['start'] != old_boot['start'], 'restart did not change the daemon identity')
            again = until('the fresh daemon published the original key', 240, lambda: next((row for row in
                notices(case, 'native-next', 'wire') if row['asked'] >= started and accepted(row)), None), failure=AssertionError)
            need(again['key'] == key and again['duplicate'] == (mode == 'lost-ack'),
                 'the restarted publication changed key or Envoy acceptance state')
            keep(case.dir / 'publication-after-restart.json', again)
            stable(before, need(case.claim(launch['session']), 'the restarted daemon lost the worker'), 'daemon restart')
            stage('off', case.issue, 'model')
        next_attempt, next_launch = until('the converted next task was reported', 700,
                                         lambda: case.reported('native-next'), failure=AssertionError)
        need(next_attempt['id'] == attempt['id'] and next_launch['session'] == launch['session'] and
             next_launch['number'] == launch['number'], 'the reported task did not retain its launch')
        talk = keep(case.dir / 'next-conversation.json', case.get('conversation', 'cedar'))
        notice = f"attempt {attempt['id']}, launch {launch['number']}."
        heard = messages(talk, notice)
        need(len(heard) == 1, f'the converted worker saw {len(heard)} copies of its next notice')
        direct = [row for row in wire('dispatch-task-read') if accepted(row) and for_launch(row, attempt, launch)]
        need(len(direct) == 1 and direct[0]['session'] == launch['session'] and
             marker('native-next') in direct[0]['text'],
             'the converted worker did not get exactly its next task by a single direct read')
        confirmed = need(bound(attempt, launch, direct[0]['text']), 'Dispatch did not bind the text it returned')
        need(confirmed['binding'] == direct[0]['binding'], 'the direct read gave a different binding')
        keep(case.dir / 'next-task-authorization.json', confirmed)
        need(result(talk, direct[0]['text']), 'the direct read did not reach the worker tool result')
        if not unread:
            need(direct[0]['asked'] >= started, 'the direct read predates the daemon restart')
            actual = [row for row in notices(case, 'native-next', 'wire') if accepted(row)]
            need(all(row['key'] == key for row in actual) and
                 sum(not row['duplicate'] for row in actual) == 1, 'Envoy accepted multiple notices or keys')
            need(not any(row.get('session') == launch['session'] and row.get('task') and
                         marker('native-next') in row['task'] for row in wire('claim-http')),
                 'the converted task came from the plugin route')
        else:
            nudges = messages(talk, BEGIN)
            turns = {row['end']['turn']: row for row in wire('launcher_turn_ended')
                     if row['session'] == launch['session'] and
                     heard[0]['at'] <= epoch(row['end']['at']) < direct[0]['asked']}
            turn = next(iter(turns.values()), None)
            need(len(nudges) == 1 and len(turns) == 1 and
                 -0.5 <= nudges[0]['at'] - epoch(turn['end']['at']) <= 5 and
                 nudges[0]['at'] <= direct[0]['asked'], 'the unread notice did not earn one immediate launcher read prompt')
            need(not any(BEGIN in row.get('text', '') for row in case.get('published')),
                 'the direct read prompt went through Envoy')
            keep(case.dir / 'unread-turn.json', turn)
        keep(case.dir / 'next-task-read.json', direct[0])
        case.snapshot('after-next', 'cedar')
    finally:
        case.capture()


def wake_delivery(case, task, attempt, launch):
    session = launch['session']
    accepted_notices = [row for row in notices(case, task, 'wire') if accepted(row) and not row['duplicate']]
    need(len(accepted_notices) == 1, f'{task}: expected one Envoy acceptance, got {len(accepted_notices)}')
    notice = accepted_notices[0]
    need(notice['to'] == session and for_launch(notice['payload'], attempt, launch),
         f'{task}: Envoy accepted a notice for a different launch or session')
    need(marker(task) not in json.dumps(notice), f'{task}: the Envoy notice exposed assignment text')
    registrations = [row for row in wire('envoy-registration') if accepted(row) and row.get('session') == session]
    need(any(row['at'] <= notice['asked'] and row['hasDelivery'] for row in registrations),
         f'{task}: no prior Envoy registration for the recipient')
    talk = case.get('conversation', 'cedar')
    heard = messages(talk, f"attempt {attempt['id']}, launch {launch['number']}.")
    need(len(heard) == 1 and marker(task) not in heard[0]['text'],
         f'{task}: expected one text-free notice in the worker conversation')
    reads = [row for row in wire('dispatch-task-read') if accepted(row) and for_launch(row, attempt, launch)]
    need(reads and all(row['session'] == session and marker(task) in row['text'] for row in reads),
         f'{task}: Dispatch did not return the assignment to the authorized session')
    identity = (reads[0]['binding'], reads[0]['text'], reads[0]['readAt'])
    need(all(identity) and all((row['binding'], row['text'], row['readAt']) == identity for row in reads),
         f'{task}: the binding, assignment or first read time changed on a repeat')
    confirmations = [row for row in wire('dispatch-binding') if for_launch(row, attempt, launch) and
                     row.get('session') == session and row.get('binding') == identity[0] and
                     accepted(row) and row['at'] < reads[0]['asked']]
    need(confirmations, f'{task}: the first read preceded confirmation of the launch and session')
    need(result(talk, identity[1]), f'{task}: the assignment did not reach the worker tool result')
    need(not [row for row in wire('claim-http') if row.get('session') == session and
              row['path'] in ('/legion/v1/claims/task', '/legion/v1/claims/task/permission')],
         f'{task}: the converted worker fetched its assignment or permission from the daemon')
    first = task == 'native-first'
    model_notice = 'firstNotice' if first else 'nextNotice'
    model_task = 'firstTask' if first else 'nextTask'
    requests = wire('model-request')
    need(any(row.get(model_notice) and not row.get(model_task) for row in requests) and
         any(row.get(model_task) and row['asked'] >= reads[0]['asked'] for row in requests),
         f'{task}: the model trace does not show the notice before the fetched task')
    return {'notice': notice, 'registrations': registrations, 'confirmations': confirmations,
            'reads': reads, 'model': [row for row in requests if row.get(model_notice) or row.get(model_task)]}


def converted_wake():
    keep(OUT / 'converted-roles.json', json.loads(stage('project', 'roles')))
    case = Case('converted-wake', block('native-first', 'cedar',
                'Run `dispatch task start` again in a separate command before reporting. ' + NATIVE_REPORT) +
                block('native-next', 'cedar', NATIVE_REPORT, 'native-first'))
    try:
        case.create()
        stage('on', case.issue, 'model', 'hold', '--from', 'pod',
              '--body', f'A task of {case.issue} waits for you: [^"\\n]*#(?:b-)?native-first')
        case.run_cli('start')
        keep(case.dir / 'selected.json', until('the supplied plan is selected', 600, case.selected))
        attempt, launch = until('the first task is bound', 500, lambda: case.launch('native-first'))
        session = launch['session']
        until('the notice reaches a real worker model request', 180, lambda: [
            row for row in json.loads(stage('met', case.issue)) if row.get('requests', 0)])
        need(not [row for row in wire('dispatch-task-read') if for_launch(row, attempt, launch)],
             'the worker read the task before the daemon could be stopped')
        before = keep(case.dir / 'claim-before.json', need(case.claim(session), 'the worker is not running'))
        agents_before = keep(case.dir / 'agents-before.json', case.get('agents'))
        old_daemon = keep(case.dir / 'daemon-before.json', case.get('daemon'))
        case.restart_needs_start = True
        stage('do', case.issue, 'daemon', 'stop', limit=650)
        deployment = json.loads(kubectl('get', 'deployment/legion-daemon', '-o', 'json'))
        need(deployment['spec']['replicas'] == 0 and not deployment['status'].get('readyReplicas'),
             'the daemon has not stopped')
        offline = time.time()
        stage('on', case.issue, 'dispatch', 'lose-answer', '--from', 'pod',
              '--match', f'GET /api/internal/agents/{re.escape(session)}/task(?:\\?|$)', '--times', '1')
        stage('off', case.issue, 'model')
        until('the converted worker reported while the daemon was stopped', 780,
              lambda: case.reported('native-first'), failure=AssertionError)
        first = keep(case.dir / 'first-delivery.json', wake_delivery(case, 'native-first', attempt, launch))
        hits = keep(case.dir / 'lost-answer.json', json.loads(stage('met', case.issue)))
        need(any(row.get('requests') == 1 for row in hits), 'the loss of a Dispatch reply never happened')
        need(len(first['reads']) >= 2 and all(row['asked'] >= offline for row in first['reads']),
             'the worker did not make repeat reads of the same assignment while the daemon was stopped')
        ended_turn = until('the worker answered after reporting', 120, lambda: [
            row for row in case.get('conversation', 'cedar')
            if row.get('kind') == 'answer' and (row.get('at') or 0) >= offline])
        keep(case.dir / 'turn-ended-while-offline.json', ended_turn)
        keep(case.dir / 'offline-window.json', {'start': offline, 'end': time.time()})
        stage('off', case.issue, 'dispatch')
        stage('do', case.issue, 'daemon', 'start', limit=650)
        case.restart_needs_start = False
        new_daemon = keep(case.dir / 'daemon-after.json', case.get('daemon'))
        need(old_daemon['start'] and new_daemon['start'] != old_daemon['start'], 'release did not change the daemon process')
        next_attempt, next_launch = until('the next converted assignment was reported', 780,
                                          lambda: case.reported('native-next'), failure=AssertionError)
        need(next_launch['session'] == session, 'release changed the worker session')
        keep(case.dir / 'next-delivery.json', wake_delivery(case, 'native-next', next_attempt, next_launch))
        after = keep(case.dir / 'claim-after.json', need(case.claim(session), 'release lost the worker claim'))
        stable(before, after, 'converted release and next assignment')
        agents_after = keep(case.dir / 'agents-after.json', case.get('agents'))
        need(worker_pids(before, agents_before) == worker_pids(after, agents_after), 'release replaced a worker process')
        case.snapshot('after-next', 'cedar')
        say('PASS converted first and repeated reads with the daemon stopped and next delivery on the original process')
    finally:
        case.capture()


def main():
    guard()
    keep(OUT / 'initial-roles.json', json.loads(stage('project', 'roles')))
    observation = os.environ.get('CASE_OBSERVATION')
    if observation == 'converted-wake':
        converted_wake()
        return
    if observation in ('converted-refused', 'converted-lost-ack', 'converted-unread'):
        keep(OUT / 'converted-roles.json', json.loads(stage('project', 'roles')))
        converted(observation.removeprefix('converted-'))
        say(f'PASS {observation}')
        return
    legacy()
    if observation == 'legacy-silence':
        return
    stage('project', 'roles', 'set', 'architect', 'planner', limit=650)
    keep(OUT / 'converted-roles.json', json.loads(stage('project', 'roles')))
    for mode in ('refused', 'lost-ack', 'unread'):
        say(f'converted case {mode}')
        converted(mode)
    say('PASS stored plugin recovery, two-hour wait, converted publication replay, and unread notice')


if __name__ == '__main__':
    try:
        main()
    except AssertionError as error:
        say(f'FAIL {error}')
        raise SystemExit(1)
    except (Missing, ValueError, KeyError, OSError, subprocess.TimeoutExpired) as error:
        say(f'UNKNOWN {error}')
        traceback.print_exc()
        raise SystemExit(2)
    finally:
        say(f"model requests forwarded: {len(wire('model-request'))}")
