#!/usr/bin/env python3
"""Read which agents production's daemons stopped, and which way each role runs. It changes nothing."""

import argparse
import bisect
import collections
import contextlib
import datetime as dt
import functools
import io
import json
import pathlib
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

UTC = dt.timezone.utc
PROJECTS = 6
DAYS = 7
TEN = dt.timedelta(minutes=10)
MINUTE = dt.timedelta(minutes=1)
MOMENT = dt.timedelta(seconds=5)
HOUR = dt.timedelta(hours=1)
KEPT = dt.timedelta(days=23)

STARTED = 'legion daemon started'
ROLES = 'taskway: the launcher runs the program of these roles, which read their task from Dispatch'
LAUNCHED = 'supervise: launched'
TURN_V1 = ('supervise: a turn started', 'supervise: a turn ended')
TURN_V2 = 'taskway: a turn of an agent that the launcher runs has ended'
COUNTED = 'supervise: prompt failure'
FAILED = ('supervise: claim failed', 'supervise: claim exhausted')
RETIRED = 'supervise: retired after prompt failures'
ENDED_WORK = 'supervise: the relaunch ended work the agent had running'
CUT = "supervise: the end cuts the claim's turn off"
ENDING = "supervise: ending the claim's session"
ENDED = "supervise: the claim's session ended; the claim is queued with its session kept"
FRESH = 'supervise: a fresh session of the agent: its session is left behind and a new agent launched'
GONE = 'supervise: process died'
DISPLACED = ('supervise: the process was displaced through no fault of its own, its pod replaced by the daemon, its pod ended by '
             "something outside it, or it another runtime's process this daemon takes over")
REPLACED = (
    'supervise: the process speaks another plugin contract; relaunching it onto the current plugin',
    'supervise: the process is alive at a stale address; replacing it with one at the current address',
)
OLDER_SUSPENDED = 'supervise: suspended'
OLDER_CUT = "supervise: the agent's turn has not ended; suspending it mid-turn"
OLDER_HEAD = ("supervise: the reviewer's process works at another head than its record's; it is started again at the record's head "
              'before it is handed anything')
STOPS = (*FAILED, RETIRED, ENDED_WORK, CUT, ENDING, ENDED, FRESH, GONE, DISPLACED, *REPLACED, OLDER_SUSPENDED, OLDER_CUT, OLDER_HEAD)

COUNT, CONTROLLER, DAEMON, FAILURE, UNKNOWN, PERSON, DISPATCH, POD, DIED, ASKED = WORST = (
    'a count of messages', 'the controller', 'the daemon', 'a failure', 'a cause that this query does not know', 'a person', 'Dispatch',
    'the end of its pod', 'the end of its program', 'somebody whom the log does not name',
)
ORDERED = {
    'api: the controller stopped an agent': CONTROLLER, 'api: the controller suspended an agent': CONTROLLER,
    'api: the operator stopped an agent': PERSON, 'api: the operator suspended an agent': PERSON, 'api: operator request': PERSON,
}
STOPPED = ('api: the controller stopped an agent', 'api: the operator stopped an agent')
CANCELLED = {'api: the controller cancelled a turn of an agent': CONTROLLER, 'api: the operator cancelled a turn of an agent': PERSON}
CAUSES = (
    ('the daemon retired it after its prompts came to nothing', COUNT),
    ('its claim was stopped', ASKED),
    ('the daemon ended its session', ASKED),
    ('its pod was replaced', POD),
    ('its pod was ended from outside it', POD),
    ('the kubelet evicted the pod', POD),
    ("the pod's roles container", POD),
    ('the process died', DIED),
    ('its claim failed', FAILURE),
    ('its agent ', FAILURE),
    ('it ran an older plugin', DAEMON),
    ('its address changed', DAEMON),
    ('the head it reviews moved', DAEMON),
    ('its last turn ran while the pull request stood at', DAEMON),
    ('its turn showed no progress for', DAEMON),
    ('its claim showed no progress for', DAEMON),
    ('its turn stayed open longer than', DAEMON),
    ('it was suspended (controller)', CONTROLLER),
    ('it was suspended (operator)', PERSON),
    ('it was suspended (', ASKED),
)
SENT = re.compile(r'(the tree of )?[A-Z][A-Z0-9]*-\d+(:| is | was cancelled| lingers| left | moved )|task .* of [A-Z][A-Z0-9]*-\d+ was stopped by its owner')
CLAIM = re.compile(r'legion-(?P<project>[a-z0-9]+)-(?:(?P<issue>[a-z0-9]+-\d+)-)?(?P<role>[a-z][a-z-]*?)(?:-\d+)?')
ROLE_NAMES = ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger', 'controller')
NEVER_RAN = 'launch_refused'
WORK = re.compile(r'(?:(?P<role>[a-z0-9-]+): )?(?P<what>agent_start|agent_end|tool_execution_start)(?: (?P<tool>\S+))?')
HANDOFF = re.compile(r'[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}')
PROGRAMS = {'omp': 'Oh My Pi', 'claude': 'Claude Code', 'codex': 'Codex'}


class Unread(Exception):
    """Something that the reading needs did not come."""


def parse_time(text):
    whole, _, rest = text.removesuffix('Z').partition('.')
    return dt.datetime.strptime(whole, '%Y-%m-%dT%H:%M:%S').replace(
        microsecond=int(rest[:6].ljust(6, '0')) if rest else 0, tzinfo=UTC)


def show(at):
    return at.strftime('%Y-%m-%dT%H:%M:%SZ')


def run(*command):
    done = subprocess.run(command, capture_output=True, text=True, timeout=300)
    if done.returncode != 0:
        raise Unread(f'{" ".join(command[:3])}: {(done.stderr or done.stdout).strip()[:300]}')
    return done.stdout


def fetch(url, headers, body=None):
    request = urllib.request.Request(url, headers=headers, data=body and json.dumps(body).encode())
    with urllib.request.urlopen(request, timeout=120) as answer:
        return json.load(answer)


class Logs:
    """Cloud Logging, page by page, slower than the 60 reads a minute that all readers of a project share.

    A page that does not come ends the reading, so no list is short unsaid. An answer 401 asks gcloud for a new token,
    because gcloud gives a token that it still has, whatever is left of its hour.
    """

    def __init__(self, project, cluster, namespace):
        self.project, self.cluster, self.namespace = project, cluster, namespace
        self.token, self.token_at, self.last = None, 0, 0

    def page(self, body):
        for wait in (5, 15, 30, 60, 60, None):
            time.sleep(max(0, self.last + 1.5 - time.monotonic()))
            self.last = time.monotonic()
            if self.token is None or time.monotonic() - self.token_at > 1800:
                self.token, self.token_at = run('gcloud', 'auth', 'print-access-token').strip(), time.monotonic()
            try:
                return fetch('https://logging.googleapis.com/v2/entries:list',
                             {'Authorization': f'Bearer {self.token}', 'Content-Type': 'application/json'}, body)
            except urllib.error.HTTPError as error:
                if error.code == 401:
                    self.token = None
                elif error.code not in (429, 500, 502, 503, 504):
                    wait = None
                if wait is None:
                    raise Unread(f'the logs answered {error.code}: {error.read().decode()[:300]}') from error
            except OSError as error:
                if wait is None:
                    raise Unread(f'the logs did not answer: {error}') from error
            time.sleep(wait)
        raise AssertionError('unreachable')

    def read(self, pod, since, until, rest='', container='legion', cluster=None, first=None, newest=False):
        where = [
            f'resource.labels.cluster_name="{cluster or self.cluster}"',
            f'resource.labels.namespace_name="{self.namespace}"',
            f'resource.labels.container_name="{container}"', f'resource.labels.pod_name{pod}',
            f'timestamp>="{show(since)}"', f'timestamp<"{show(until)}"',
        ]
        body = {'resourceNames': [f'projects/{self.project}'], 'filter': ' AND '.join(where + [rest] * bool(rest)),
                'orderBy': 'timestamp desc' if newest else 'timestamp asc', 'pageSize': first or 1000}
        lines = []
        while True:
            answer = self.page(body)
            lines += [line_of(entry) for entry in answer.get('entries', [])]
            if first and len(lines) >= first:
                return lines[:first]
            if not answer.get('nextPageToken'):
                return lines
            body['pageToken'] = answer['nextPageToken']


def line_of(entry):
    """One log line: when, the pod, and what the daemon or the launcher wrote."""
    pod = entry.get('pod') or entry.get('pod_name') or entry.get('resource', {}).get('labels', {}).get('pod_name', '')
    said = entry.get('jsonPayload')
    return {'timestamp': entry['timestamp'], 'pod': pod, **({'jsonPayload': said} if said else {'text': entry.get('textPayload') or entry.get('text', '')})}


def messages(words):
    return 'jsonPayload.msg=(' + ' OR '.join(json.dumps(word) for word in words) + ')'


def daemon_of(name):
    return f'=~"^legion-{name}-daemon-"'


def by_claim(lines):
    """What the daemon's lines say of each claim, in order. A line that two readings hold counts once."""
    claims = collections.defaultdict(dict)
    for line in lines:
        said = line.get('jsonPayload') or {}
        if said.get('claim'):
            at = parse_time(line['timestamp'])
            claims[said['claim']][at, json.dumps(said, sort_keys=True)] = (at, said)
    return {claim: [rows[key] for key in sorted(rows)] for claim, rows in claims.items()}


def asker_of(said):
    """Who asked for an end: the name that the daemon wrote, or the event of Dispatch that its reason tells."""
    by, reason = said.get('by'), str(said.get('reason', ''))
    if by in ('operator', 'controller'):
        return PERSON if by == 'operator' else CONTROLLER
    if SENT.match(reason):
        return DISPATCH
    return ASKED if not reason or said.get('projectRelease') or by == 'project_release' or 'is paused' in reason else DAEMON


def group_of(said):
    """The cause that one line gives, whether it cut a turn, and whether the agent stays stopped."""
    message, cause = said['msg'], str(said.get('cause', ''))
    turn = bool(said.get('turn') or said.get('taskTurn')) or message in (CUT, OLDER_CUT)
    if message in FAILED:
        return (COUNT if cause == 'prompt_retires_exhausted' else FAILURE), False, True
    if message in (CUT, ENDING, FRESH, OLDER_SUSPENDED, OLDER_CUT):
        return asker_of(said), turn, False
    if message in (*REPLACED, OLDER_HEAD):
        return DAEMON, turn, False
    fixed = {RETIRED: COUNT, GONE: DIED}.get(message) or (ASKED if message == ENDED and not cause else None)
    return fixed or next((group for start, group in CAUSES if cause.startswith(start)), UNKNOWN), turn, False


def why_of(said):
    words = [str(said[key]) for key in ('cause', 'why', 'reason', 'by') if said.get(key)]
    return ': '.join(words) or said['msg'].removeprefix('supervise: ')


def life_of(said):
    """The number of the start that a line names. Each start of an agent's program is one life."""
    number = str(said.get('generation', str(said.get('incarnation', '')).rpartition('/')[2]))
    return int(number) if number.isdigit() else None


def rank_of(group, turn):
    """What decides the cause of an end that several lines tell: a count, then a named cause, then a line that saw the turn, then the worst."""
    return group != COUNT, group == ASKED, not turn, WORST.index(group)


def ends_of(claim, rows):
    """The ends of one agent's lives and turns. Lines of one life within seconds are one end."""
    numbers = [(life_of(said), said['msg'] == LAUNCHED) for _, said in rows if life_of(said) is not None]
    current = numbers[0][0] - numbers[0][1] if numbers else None
    events, launched, ended, last = [], None, None, None

    def add(at, life, group, turn, stays, why):
        events.append({'claim': claim, 'at': at, 'last': at, 'life': life, 'group': group, 'turn': turn, 'stays': stays, 'why': [why], 'rank': rank_of(group, turn)})
        return events[-1]

    for at, said in rows:
        number = life_of(said)
        if said['msg'] == LAUNCHED:
            if ended is False and number != launched:
                add(at, launched, UNKNOWN, False, False, 'it started again, and no line says how its program ended before')
            current = launched = number
            ended, last = False, None
        elif said['msg'] == ENDING and said.get('process') is False:
            continue
        elif said['msg'] in STOPS:
            life = current if number is None else number
            ended = bool(ended) or life is None or launched is None or life >= launched
            group, turn, stays = group_of(said)
            if last is None or last['life'] != life or at - last['last'] > MOMENT:
                last = add(at, life, group, turn, stays, why_of(said))
                continue
            last['rank'], last['group'] = min((last['rank'], last['group']), (rank_of(group, turn), group))
            last['last'] = at
            last['turn'] |= turn
            last['stays'] |= stays
            last['why'].append(why_of(said))
        elif said['msg'] in STOPPED and not ended:
            last, ended = add(at, current, ORDERED[said['msg']], False, False, said['msg'].removeprefix('api: ')), True
    begun = [at for at, said in rows if said['msg'] == LAUNCHED]
    for at, said in rows:
        near = [event for event in events if event['group'] == ASKED and abs(event['at'] - at) <= MINUTE
                and not any(min(event['at'], at) < start <= max(event['at'], at) for start in begun)] if said['msg'] in ORDERED else []
        if near:
            min(near, key=lambda event: abs(event['at'] - at))['group'] = ORDERED[said['msg']]
    cancelled = {said['turn']: CANCELLED[said['msg']] for _, said in rows if said['msg'] in CANCELLED and said.get('turn')}
    for at, said in rows:
        if said['msg'] != TURN_V2 or said.get('reason') not in ('stopped', 'interrupted'):
            continue
        life, sender = life_of(said), cancelled.get(said.get('turn'), UNKNOWN)
        end = next((event for event in events if life is not None and event['life'] == life), None) if said['reason'] == 'interrupted' else None
        if end:
            end['turn'] = True
        else:
            add(at, life, sender, True, False, f"its turn ended with the reason {said['reason']}")
    return events


def events_of(lines):
    """Every end of an agent's life, and every turn that somebody stopped.

    The launcher reports an interrupted turn when it runs again, minutes after the end that interrupted it. Its line names
    the life that had the turn, so it belongs to the end of that life. Between two starts of one agent there is an end: where
    no line tells it, the event says so.
    """
    return sorted((event for claim, rows in by_claim(lines).items() for event in ends_of(claim, rows)), key=lambda event: (event['at'], event['claim']))


def wrong(event):
    """Whether the event breaks the rule: no count of messages stops an agent, and only a person, Dispatch or its pod ends its turn."""
    return event['group'] == COUNT or event['turn'] and event['group'] in (CONTROLLER, DAEMON, FAILURE)


def unclear(event):
    return event['group'] == UNKNOWN or event['turn'] and event['group'] in (ASKED, DIED)


def work_of(claim, agent):
    """What the pod's log says of one agent's work. A controller is alone in its pod, and its lines name no role."""
    role = claim.removeprefix(pod_of(claim)).lstrip('-') or 'controller'
    found = ((line['timestamp'], WORK.match(line.get('text', ''))) for line in agent)
    return [(at, each['what'], each['tool']) for at, each in found if each and (each['role'] or 'controller') == role]


def maybe_open(event, rows, work):
    """Whether a turn can have been open at the event: a line shows one that had not ended, or nothing could show it.

    Of a turn of Legion v2 the daemon writes only the end, so only the pod's log shows one that began after it. The last
    end in that log must be the one of the newest turn: it comes just before the daemon's line, and after the line of the
    turn before. A turn that was interrupted has not ended, because the next launcher goes on with it.
    """
    turns = [(at, said['msg']) for at, said in rows if at <= event['last'] and (said['msg'] in TURN_V1 or said['msg'] == TURN_V2)]
    if work and (work[-1][1] != 'agent_end' or work[-1][2] == '_interrupted'):
        return True
    if not turns or turns[-1][1] != TURN_V2:
        return bool(turns) and turns[-1][1] == TURN_V1[0]
    earlier = [at for at, _ in turns[-2:-1]]
    return not work or parse_time(work[-1][0]) <= max([turns[-1][0] - MINUTE, *earlier])


def said_before(event, rows, agent, pod_last=None):
    """What the agent did in the ten minutes before, from the daemon's lines and its pod's log. None is not known.

    The daemon writes two lines for the end of a turn of Legion v1. The one with a sequence is not counted.
    """
    if NEVER_RAN in event['why'][-1]:
        return 'it never started'
    begin, end = (bisect.bisect(rows, at, key=lambda row: row[0]) for at in (event['at'] - TEN, event['last']))
    turns = collections.Counter(said['msg'] for _, said in rows[begin:end] if 'sequence' not in said)
    work = work_of(event['claim'], agent)
    done = collections.Counter(what for _, what, _ in work)
    tools = collections.Counter(tool for _, what, tool in work if what == 'tool_execution_start')
    started, ended = max(turns[TURN_V1[0]], done['agent_start']), max(turns[TURN_V1[1]] + turns[TURN_V2], done['agent_end'])
    parts = []
    if turns[COUNTED]:
        parts.append(f'{turns[COUNTED]} messages counted as failures')
    if started or ended:
        parts.append(f'{started} turns started, {ended} ended')
    if tools:
        last = max(at for at, what, _ in work if what == 'tool_execution_start')
        parts.append(f'{sum(tools.values())} tool calls ({", ".join(f"{tool} {n}" for tool, n in tools.most_common(4))}), the last at {show(parse_time(last))}')
    return '; '.join(parts) or (f'nothing: no turn and no tool call, and the last line of its pod is of {show(parse_time(pod_last))}' if pod_last else None)


def pod_of(claim):
    found = CLAIM.fullmatch(claim)
    if found is None:
        raise Unread(f'the claim {claim} has no form that this query knows')
    return f"legion-{found['project']}-{found['issue'] or 'controller'}"


def role_of(claim):
    found = CLAIM.fullmatch(claim)
    return found and found['role']


def roles_at_starts(boots):
    """Each start of the daemon, with the roles in acp_roles, which it writes before its own start line. None is no line about them."""
    named, starts = {}, []
    for line in sorted(boots, key=lambda line: (parse_time(line['timestamp']), line['jsonPayload']['msg'] == STARTED)):
        if line['jsonPayload']['msg'] == ROLES:
            named[line['pod']] = line['jsonPayload'].get('roles') or []
        else:
            starts.append((parse_time(line['timestamp']), named.pop(line['pod'], None)))
    return starts


def moves_of(boots):
    """When each role moved: at the first start of the daemon that names it, and that no later start takes back."""
    moves = {}
    for at, roles in roles_at_starts(boots):
        moves = {role: moves.get(role, at) for role in roles or []}
    return moves


def begin_of(moves, since):
    """From when a project is read: from its first move when every role that each project has has moved, else from since."""
    return max(since, min(moves.values())) if {*ROLE_NAMES} - {'controller'} <= {*moves} else since


def too_early(moves, since):
    return [f'{role} moved at {show(at)}, before {show(since)}, from where this was read: give more --days' for role, at in moves.items() if at < since]


def judge_unread(one, rows, moved):
    """What lacks to say that an agent left this message unread in a turn for ten minutes and then finished the turn. None lacks nothing."""
    sent, work = parse_time(one['sent']), work_of(one['claim'], one['agent'])
    before = [what for at, what, _ in work if parse_time(at) <= sent]
    if moved is None or sent < moved:
        return 'it was sent before the role moved'
    if before[-1:] != ['tool_execution_start']:
        return "no tool call in the log of the agent's pod was the last thing before it"
    if len(before) < len(work):
        return 'the agent did something else in the ten minutes after it'
    if one['ended'] is None or parse_time(one['ended']) < sent + TEN:
        return 'no turn of Legion v2 ended ten minutes after it or later, as the first one since'
    if one['reason'] in ('stopped', 'interrupted'):
        return f"that turn was {one['reason']} and did not end by itself"
    if any(sent <= at <= parse_time(one['ended']) and (said['msg'] == LAUNCHED or said['msg'] in STOPS) for at, said in rows):
        return 'the agent was stopped or started again before that turn ended'
    return None


def still_older(read, rows):
    """The agents of moved roles that had a turn of Legion v1 after the move and did not end or start again after it."""
    last = {line['jsonPayload']['claim']: parse_time(line['timestamp']) for line in sorted(read['v1'], key=lambda line: line['timestamp'])}
    return [f'{claim} is still on Legion v1: it had a turn at {show(at)}, after its role moved, and did not start again since' for claim, at in sorted(last.items())
            if not any(when > at and (said['msg'] == LAUNCHED or said['msg'] in STOPS) for when, said in rows.get(claim, []))]


def judge_stops(read, watch=False, paused=False):
    """The report's lines about one project, its verdict, and the list of every stopped agent. read is what read_stops saved."""
    name, missing, scope = read['name'], list(read['missing']), []
    rows, moves, since = by_claim(read['lines'] + read['turns']), moves_of(read['boots']), parse_time(read['since'])
    events = [event for event in events_of(read['lines']) if event['at'] >= moves.get(role_of(event['claim']), since)]
    report = [f"{name}: {len(read['lines'])} lines about starts and stops, {read['since']} to {read['until']}; "
              f"{read['probes_found']} of {read['probes']} looks at the daemon's log found a line"]
    if not read['lines'] and not read['probes_found']:
        missing.append("no line of its daemon's log came")
    if read['probes_found'] < read['probes']:
        missing.append(f"{read['probes'] - read['probes_found']} of {read['probes']} looks at the daemon's log found no line")
    nameless = sum(not (line.get('jsonPayload') or {}).get('claim') for line in read['lines'])
    if nameless:
        missing.append(f'{nameless} lines about a stop name no agent')
    old = sorted({*ROLE_NAMES, *filter(None, map(role_of, rows))} - {'controller'} - {*moves})
    if 'controller' not in moves and any(role_of(claim) == 'controller' for claim in rows):
        old.append('controller')
    if not read['boots']:
        missing.append('no start of its daemon was found, so the way of its roles is not known')
    elif old:
        scope.append(f"{', '.join(old)} {'is' if len(old) == 1 else 'are'} on Legion v1, and {'its' if len(old) == 1 else 'their'} stops count from {read['since']}")
    report += [f'  {role} is on Legion v2 since {show(at)}, and its stops count from there' for role, at in sorted(moves.items())]
    missing += too_early(moves, since) + still_older(read, rows)
    lacks = [(one, judge_unread(one, rows.get(one['claim'], []), moves.get(role_of(one['claim'])))) for one in read['unread']]
    for one, lack in lacks:
        about = f"the message of {one['sent']} to {one['claim']}"
        if lack:
            missing.append(f'{about} shows nothing: {lack}')
        else:
            report.append(f"  {about} was unread for at least ten minutes of a turn, longer than Legion v1 allowed, and the turn ended at {one['ended'][:19]}Z")
    if paused:
        report.append('  named as paused: its test issue, with the message that stays unread, runs when the pause ends')
    elif not lacks:
        scope.append('no --unread names a message that an agent left unread in a turn for ten minutes')
    listed = []
    for event in events:
        pod = read['pods'].get(key_of(event), {})
        before = said_before(event, rows.get(event['claim'], []), pod.get('agent', []), pod.get('pod_last'))
        work = work_of(event['claim'], pod.get('agent', []))
        line = (f"STOPPED {show(event['at'])} {event['claim']} by {event['group']}{', in a turn' if event['turn'] else ''}"
                f"{', and it stays stopped' if event['stays'] else ''}: {'; '.join(dict.fromkeys(event['why']))[:300]}")
        listed += [line, f"  before: {before or 'no turn began or ended, in the lines of the daemon'}"]
        if unclear(event):
            missing.append(f"{key_of(event)} was stopped{' in a turn' if event['turn'] else ''} by {event['group']}")
        elif event['stays'] and not event['turn'] and event['group'] == FAILURE and maybe_open(event, rows.get(event['claim'], []), work):
            missing.append(f'{key_of(event)} failed, and the logs do not show that its last turn had ended')
        elif before is None and (wrong(event) or event['stays'] and not event['turn']):
            missing.append(f"what {event['claim']} did before {show(event['at'])} is not in the logs")
        if wrong(event) or unclear(event) or event['stays']:
            report += [f'  {each}' for each in listed[-2:]]
    for (group, turn), count in sorted(collections.Counter((event['group'], event['turn']) for event in events).items(), key=lambda item: (WORST.index(item[0][0]), item[0][1])):
        report.append(f"  {count} stops by {group}, {'in a turn' if turn else 'not in a turn'}")
    by_count = [event for event in events if event['group'] == COUNT]
    in_turn = sum(wrong(event) for event in events) - len(by_count)
    counts = (f"{len(by_count)} stops because of a count of messages, {sum(event['stays'] for event in by_count)} of them for good; "
              f'{in_turn} turns ended by the controller, the daemon or a failure; {sum(map(unclear, events))} stops that the log does not explain')
    if watch:
        report += [f'  not the whole check: {reason}' for reason in scope]
    else:
        missing += scope
    verdict = 'FAIL' if by_count or in_turn else 'UNKNOWN' if missing else 'WATCHED' if watch else 'PASS'
    report += [f'  UNKNOWN {reason}' for reason in missing]
    report.append(f'{verdict} {name}: {counts}')
    return report, verdict, listed


def key_of(event):
    return f"{event['claim']} {show(event['at'])}"


def looks_at(logs, name, since, until):
    """How many looks at the daemon's log there are in this time, one hour in each six, and how many found a line."""
    probes, found = max(1, -((since - until) // (6 * HOUR))), 0
    for number in range(probes):
        end = until if number == probes - 1 else since + (6 * number + 1) * HOUR
        found += bool(logs.read(daemon_of(name), max(since, end - HOUR), end, first=1))
    return {'probes': probes, 'probes_found': found}


def boots_of(logs, name, since, until):
    """The daemon's lines about its starts and their acp_roles, with the last start before since."""
    starts = messages((STARTED, ROLES))
    boots = logs.read(daemon_of(name), since, until, starts)
    for earlier in logs.read(daemon_of(name), since - KEPT, since, messages((STARTED,)), first=1, newest=True):
        before = logs.read(f"=\"{earlier['pod']}\"", since - KEPT, since, starts)
        older = [number for number, line in enumerate(before) if line['jsonPayload']['msg'] == STARTED][:-1]
        boots = before[older[-1] + 1 if older else 0:] + boots
    return boots


def where_of(claim):
    """The pod and the container whose log tells an agent's work."""
    return f'="{pod_of(claim)}"', 'controller' if claim.endswith('-controller') else 'roles'


SAYS_WORK = 'textPayload=~"^([a-z0-9-]+: )?(agent_start|agent_end|tool_execution_start)"'


def read_stops(logs, name, agents, since, until, unread=()):
    """Every line about starts and stops of one project, with looks that show whether the log is whole."""
    boots = boots_of(logs, name, since, until)
    moves = moves_of(boots)
    since = begin_of(moves, since)
    read = {'name': name, 'since': show(since), 'until': show(until), 'missing': [], 'lines': [], 'turns': [], 'boots': boots, 'unread': [], 'v1': [],
            'pods': {}, **looks_at(logs, name, since, until)}
    daemon = daemon_of(name)
    for role, at in moves.items():
        turns = logs.read(daemon, max(since, at), until, f'{messages(TURN_V1)} AND jsonPayload.claim=~"-{role}(-[0-9]+)?$"')
        read['v1'] += [line for line in turns if role_of(line['jsonPayload']['claim']) == role]
    for claim, sent in unread:
        pod, box = where_of(claim)
        ended = logs.read(daemon, sent, until, f'{messages((TURN_V2,))} AND jsonPayload.claim="{claim}"', first=1)
        read['unread'].append({'claim': claim, 'sent': show(sent), 'agent': logs.read(pod, sent - TEN, sent + TEN, SAYS_WORK, box, agents),
                               'ended': ended[0]['timestamp'] if ended else None, 'reason': ended[0]['jsonPayload'].get('reason') if ended else None})
    orders = [words for words in (*ORDERED, *CANCELLED) if words != 'api: operator request']
    for rest in (messages((LAUNCHED, *STOPS, *orders)), f'{messages((TURN_V2,))} AND jsonPayload.reason=("stopped" OR "interrupted")',
                 f'{messages(("api: operator request",))} AND jsonPayload.route=~"/(stop|suspend)$"'):
        read['lines'] += logs.read(daemon, since, until, rest)
    events = [event for event in events_of(read['lines']) if NEVER_RAN not in event['why'][-1]]
    for start in range(0, len(events), 100):
        few = events[start:start + 100]
        each = ' OR '.join(f'(jsonPayload.claim="{event["claim"]}" AND timestamp>="{show(event["at"] - TEN)}" AND timestamp<="{show(event["last"])}")' for event in few)
        read['turns'] += logs.read(daemon, few[0]['at'] - TEN, max(event['last'] for event in few) + MOMENT, f'{messages((*TURN_V1, TURN_V2, COUNTED))} AND ({each})')
    for event in events:
        if wrong(event) or unclear(event) or event['stays']:
            begin, end = event['at'] - TEN, event['last'] + dt.timedelta(seconds=1)
            pod, box = where_of(event['claim'])
            last = logs.read(pod, begin - dt.timedelta(days=1), end, '', box, agents, first=1, newest=True)
            read['pods'][key_of(event)] = {
                'agent': logs.read(pod, begin, end, SAYS_WORK, box, agents),
                'pod_last': last[0]['timestamp'] if last else None,
            }
    return read


def saved_lines(path):
    """The JSON log lines in a file, whatever text stands around them."""
    return [line_of(json.loads(text)) for text in pathlib.Path(path).read_text().splitlines() if text.startswith('{')]


def judge_saved(files, want):
    """Whether the query finds each stop that is known to be in saved lines."""
    try:
        lines = [line for path in files for line in saved_lines(path)]
        rows = by_claim(lines)
        found = {f"{event['claim']}@{show(event['at'])}": event for event in events_of(lines) if event['group'] == COUNT and event['stays']}
    except (OSError, KeyError, ValueError) as error:
        print(f'UNKNOWN the saved lines cannot be read: {type(error).__name__}: {error}')
        return 2
    for each in want:
        print(f"  {'found' if each in found else 'NOT FOUND'} {each}: {each in found and said_before(found[each], rows[found[each]['claim']], []) or 'nothing before it in the lines'}")
    missing = [each for each in want if each not in found]
    print(f"{'UNKNOWN' if missing else 'PASS'} the query found {len(want) - len(missing)} of {len(want)} known stops because of a count of messages, and {len(found)} in all, in {len(lines)} saved lines")
    return 2 if missing else 0


def labels_of(reference, token=None):
    """The labels of an image. Without a token the registry gives one for a public image."""
    host, _, rest = reference.partition('/')
    repository, _, digest = rest.partition('@')
    repository = repository.partition(':')[0]
    try:
        token = token or fetch(f'https://{host}/token?scope=repository:{repository}:pull', {})['token']
        index = 'application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json'
        one = 'application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json'
        headers = {'Authorization': f'Bearer {token}', 'Accept': f'{index}, {one}'}
        manifest = fetch(f'https://{host}/v2/{repository}/manifests/{digest}', headers)
        if 'manifests' in manifest:
            digest = next(each['digest'] for each in manifest['manifests'] if each['platform']['architecture'] == 'amd64')
            manifest = fetch(f'https://{host}/v2/{repository}/manifests/{digest}', headers)
        return fetch(f"https://{host}/v2/{repository}/blobs/{manifest['config']['digest']}", headers)['config'].get('Labels') or {}
    except (OSError, KeyError, StopIteration) as error:
        raise Unread(f'the image {reference} did not say its version: {error}') from error


def image_of(reference):
    """The version and the commit that the labels of a public image name."""
    if not reference.startswith('ghcr.io/') or '@' not in reference:
        return None
    labels = labels_of(reference)
    return {'version': labels.get('org.opencontainers.image.version'), 'commit': labels.get('org.opencontainers.image.revision')}


def releases_of(pods, legion, labels, release, older):
    """The release of Legion in each running agent's pod. A project's own image names the image of Legion that it was built from."""
    @functools.cache
    def found(image):
        try:
            said = labels(image)
            base = f"{said.get('org.opencontainers.image.base.name')}@{said.get('org.opencontainers.image.base.digest')}"
            own = {'version': said.get('org.opencontainers.image.version'), 'commit': said.get('org.opencontainers.image.revision')}
            named = release(base) if base.startswith(f'{legion}@sha256:') else own
        except Unread:
            named = None
        named = named if named and named['commit'] else {'version': None, 'commit': None}
        return named | {'older': older(named['commit']) if named['commit'] else None}
    return [{'pod': pod['metadata']['name'], **found(box['image'])} for pod in pods if pod['status']['phase'] == 'Running'
            for box in pod['spec']['containers'] if box['name'] in ('roles', 'controller')]


def is_older(first, commit):
    """Whether a commit does not hold the commit first. None where this checkout does not have both."""
    here = ('env', 'GIT_NO_LAZY_FETCH=1', 'git', '-C', str(pathlib.Path(__file__).resolve().parent), 'merge-base', '--is-ancestor', first, commit)
    return {0: False, 1: True}.get(subprocess.run(here, capture_output=True).returncode)


def steps_of(issue):
    """The steps of all tasks of one issue in Dispatch."""
    answer = json.loads(run('dispatch', 'api', '--path', f'/api/v1/issues/{issue}/steps'))
    return [step for task in answer['tasks'] for step in task['steps']]


def read_project(logs, name, context, agents, first, since, until):
    """What one project's running daemon is, and what its log says of each role's newest agent."""
    import yaml
    kube = ('kubectl', '--context', context, '-n', logs.namespace, 'get')
    theirs = ('kubectl', '--context', agents or context, '-n', logs.namespace, 'get', 'pods', '-l', f'legion.dev/project={name}', '-o', 'json')
    read = {'name': name, 'missing': [], 'roles': {}, 'since': show(since), 'until': show(until)}
    daemon = json.loads(run(*kube, 'pods', '-l', f'app=legion-{name}-daemon', '-o', 'json'))['items']
    running = [(pod['metadata']['name'], box) for pod in daemon for box in pod['status'].get('containerStatuses', [])
               if box['name'] == 'legion' and box['ready'] and 'running' in box['state']]
    if len(running) != 1:
        read['missing'].append(f'{len(running)} daemons run, want one')
        return read
    pod, box = running[0]
    read |= {'pod': pod, 'image': box['imageID'], 'started': box['state']['running']['startedAt'], **(image_of(box['imageID']) or {})}
    config = yaml.safe_load(json.loads(run(*kube, 'configmap', f'legion-{name}-config', '-o', 'json'))['data']['legion.yaml'])
    read |= {'setting': config.get('acp_roles') or [], 'controller': config.get('controller')}
    moves = moves_of(boots_of(logs, name, since, until))
    read |= {'missing': too_early(moves, since), 'moves': {role: show(at) for role, at in moves.items()}}
    read['boots'] = logs.read(f'="{pod}"', parse_time(read['started']) - dt.timedelta(minutes=5), until, messages((STARTED, ROLES)))
    read |= looks_at(logs, name, begin_of(moves, since), until)
    read['roles'] = read_roles(logs.read, name, since, until, moves, config.get('worker_backends') or {}, functools.cache(steps_of))
    login = functools.cache(lambda: run('gcloud', 'auth', 'print-access-token').strip())
    read['first'] = first
    read['agents'] = releases_of(json.loads(run(*theirs))['items'], read['image'].partition('@')[0],
                                 lambda image: labels_of(image, None if image.startswith('ghcr.io/') else login()), functools.cache(image_of),
                                 lambda commit: is_older(first, commit) if first else None)
    return read


def read_roles(logs, name, since, until, moves, programs, ask):
    """For each role that had work since its move, or since the given time: the agent that had the newest turn, and a report."""
    daemon, turns, launches = daemon_of(name), messages((*TURN_V1, TURN_V2)), messages((LAUNCHED,))
    of = lambda *roles: f'jsonPayload.claim=~"^legion-{name}-([a-z0-9]+-[0-9]+-)?({"|".join(roles)})(-[0-9]+)?$"'
    agents, roles = collections.defaultdict(dict), {}
    for line in logs(daemon, since, until, f'{turns} AND NOT {of(*ROLE_NAMES)}') + logs(daemon, since - KEPT, until, launches):
        claim = line['jsonPayload']['claim']
        if CLAIM.fullmatch(claim) is None:
            raise Unread(f'the claim {claim} has no form that this query knows')
        agents[CLAIM.fullmatch(claim)['role']][claim] = line['timestamp']
    for role in {*ROLE_NAMES, *agents}:
        claims, first, begin, moved = dict(agents[role]), [], max(since, moves.get(role, since)), role in moves
        last = logs(daemon, begin, until, f'{turns} AND {of(role)}', first=1, newest=True)
        if not last and not any(parse_time(at) >= begin for at in claims.values()):
            continue
        claim = last[0]['jsonPayload']['claim'] if last else max(claims, key=claims.get)
        mine = f'jsonPayload.claim="{claim}"'
        if last:
            first = logs(daemon, begin, until, f'{turns} AND {mine}', first=1)
        claims.setdefault(claim, '')
        asked = {each: at for each, at in claims.items() if each == claim or parse_time(at) >= begin}
        report = accepted_report(asked, begin, until, ask, moved)
        if last and role != 'controller' and (report is None or report['handoff'] and moved):
            for line in logs(daemon, begin, until, f'{turns} AND {of(role)}'):
                asked.setdefault(line['jsonPayload']['claim'], claims.get(line['jsonPayload']['claim'], ''))
            report = accepted_report(asked, begin, until, ask, moved)
        roles[role] = {'claim': claim, 'started': claims[claim], 'agents': asked, 'program': programs.get(role) or 'omp',
                       'first': first[0] if first else None, 'last': last[0] if last else None, 'report': report}
    return roles


def accepted_report(claims, since, until, ask, moved):
    """A step that one of a role's agents finished in these days with a report. The agents that started last come first.

    A step of a plan that the daemon runs by itself names a handoff where a step of Dispatch's own tasks has the report's
    text. For a role that has moved, such a step is the answer only where there is no other.
    """
    older = None
    for claim, _ in sorted(claims.items(), key=lambda item: item[1], reverse=True):
        issue = CLAIM.fullmatch(claim)['issue']
        for step in ask(issue.upper()) if issue else []:
            if step.get('agent') == claim and step.get('report') and step.get('ended_at') and since <= parse_time(step['ended_at']) < until:
                report = {'at': step['ended_at'], 'issue': issue.upper(), 'task': step['task'], 'result': step['result'],
                          'model': step.get('model'), 'handoff': bool(HANDOFF.fullmatch(step['report']))}
                if not moved or not report['handoff']:
                    return report
                older = older or report
    return older


def judge_project(read, watch=False, paused=False):
    name, missing, old, scope = read['name'], list(read['missing']), [], []
    if 'pod' not in read:
        return [f'{name}: no daemon was read', *(f'  UNKNOWN {reason}' for reason in missing), f'UNKNOWN {name}'], 'UNKNOWN'
    boots = [line['jsonPayload'] for line in read['boots']]
    runs = next((said.get('roles') or [] for said in reversed(boots) if said['msg'] == ROLES), [])
    if not any(said['msg'] == STARTED for said in boots):
        missing.append("the running daemon's start is not in its log, so its acp_roles are only those of the setting")
        runs = read['setting']
    if sorted(runs) != sorted(read['setting']):
        missing.append(f"the daemon runs acp_roles {runs}, and the setting says {read['setting']}: it started before the setting changed")
    report = [f"{name}: version {read.get('version') or 'not known'}, commit {(read.get('commit') or 'not known')[:12]}, started {read['started'][:19]}Z",
              f"  acp_roles: {', '.join(runs) or 'none, so every role is on Legion v1'}"]
    wanted = [role for role in ROLE_NAMES if role != 'controller' or read['controller'] != 'operator']
    if 'controller' not in wanted:
        report.append('  a person starts its controller, so the daemon runs no agent of that role')
    if paused:
        report.append('  named as paused: a role without work has its test issue when the pause ends')
    missing += [f"the image {read['image']} names no {label}" for label in ('version', 'commit') if not read.get(label)]
    if not read['roles'] and not paused:
        missing.append('no agent had a turn or started since the moves')
    if read['probes_found'] < read['probes']:
        missing.append(f"{read['probes'] - read['probes_found']} of {read['probes']} looks at the daemon's log found no line, so a role can have had work that is not here")
    for role in sorted({*wanted, *read['roles']}, key=lambda role: (ROLE_NAMES.index(role) if role in ROLE_NAMES else 99, role)):
        agent, way = read['roles'].get(role), 'v2' if role in runs else 'v1'
        faults = scope if watch and way == 'v1' else old
        if way == 'v1':
            faults.append(f'{role} is on Legion v1')
        if agent is None:
            report.append(f"  {role:<12} {way}  had no work since {read['moves'].get(role, read['since'])}")
            if way == 'v2' and not paused:
                missing.append(f'{role} had no work since its move, so it needs a test issue')
            continue
        line, reported = agent['last'], agent['report']
        if reported and reported['handoff'] and way == 'v2':
            reported = None
        ran = None if line is None else 'v2' if line['jsonPayload']['msg'] == TURN_V2 else 'v1'
        if ran is None:
            missing.append(f"no turn of {agent['claim']} is in the log")
        elif ran != way:
            old.append(f"the newest {role} ran on Legion {ran}, and the setting says {way}")
        turns = 'no turn' if line is None else f"its turns from {agent['first']['timestamp'][:19]}Z to {line['timestamp'][:19]}Z"
        finished = f"a report of {reported['at'][:19]}Z, {reported['issue']} {reported['task']} {reported['result']}" if reported \
            else 'takes no task' if role == 'controller' else 'no accepted report'
        if not reported and role != 'controller':
            faults.append(f'no {role} finished a task with a report')
        report.append(f"  {role:<12} {ran or way}  {PROGRAMS.get(agent['program'], agent['program'])} by the setting  {agent['claim']} "
                      f"{'started last at ' + agent['started'][:19] + 'Z' if agent['started'] else f'started more than {KEPT.days} days before'}, {turns}; {finished}")
    if 'agents' in read:
        pods = read['agents']
        releases = collections.Counter(f"{pod['version'] or 'no version'} (commit {pod['commit'][:12]})" if pod['commit'] else 'a release that its image does not say' for pod in pods)
        report.append(f"  {len(pods)} pods of its agents run{': ' if pods else ''}{', '.join(f'{count} from {release}' for release, count in releases.most_common())}")
        if read['first'] and pods:
            late, unsaid = (sum(pod['older'] is each for pod in pods) for each in (True, None))
            report.append(f"  {late} of these {len(pods)} pods are older than {read['first']}, so their agents keep the older way until the pod is replaced"
                          + (f'; whether {unsaid} are is not known' if unsaid else ''))
    verdict = 'FAIL' if old else 'UNKNOWN' if missing else 'WATCHED' if watch else 'PASS'
    report += [f'  {reason}' for reason in old] + [f'  not the whole check: {reason}' for reason in scope] + [f'  UNKNOWN {reason}' for reason in missing]
    told = {'FAIL': 'not every role is on Legion v2 with an accepted report', 'UNKNOWN': 'what the check needs is not all known',
            'WATCHED': 'no fault in the roles that have moved', 'PASS': 'every role is on Legion v2'}
    report.append(f'{verdict} {name}: {told[verdict]}')
    return report, verdict


def log(at, msg, pod='legion-web-daemon-1', **said):
    return {'timestamp': f"{'' if 'T' in at else '2030-01-01T'}{at}Z", 'pod': pod, 'jsonPayload': {'msg': msg, **said}}


def boot(roles, at='00:00:00'):
    return [log(at, ROLES, roles=list(roles)), log(at, STARTED)]


def case(*lines, **changed):
    good = {'name': 'web', 'since': '2030-01-01T00:00:00Z', 'until': '2030-01-08T00:00:00Z', 'missing': [], 'turns': [],
            'unread': [unread()], 'v1': [], 'probes': 28, 'probes_found': 28, 'pods': {}, 'lines': list(lines), 'boots': boot(ROLE_NAMES)}
    return good | changed


def unread(*work, **changed):
    """A message that an agent left unread in a tool call for ten minutes."""
    lines = work or (('04:59:30', 'planner: agent_start'), ('04:59:50', 'planner: tool_execution_start bash'), ('05:02:00', 'tester: agent_start'))
    return {'claim': 'legion-web-web-9-planner', 'sent': '2030-01-01T05:00:00Z', 'ended': '2030-01-01T05:12:00.5Z', 'reason': 'completed',
            'agent': [{'timestamp': f'2030-01-01T{at}Z', 'pod': 'p', 'text': text} for at, text in lines]} | changed


def stored(lines):
    """A stand-in for Logs.read that answers from these lines by the words, the agents and the times of a query."""
    def read(pod, since, until, rest='', container='legion', cluster=None, first=None, newest=False):
        claims, form = re.findall(r'claim="([^"]+)"', rest), re.search(r'(NOT )?jsonPayload\.claim=~"([^"]+)"', rest)

        def asked(line):
            said = line['jsonPayload']
            claim = said.get('claim', '')
            return container == line.get('container', 'legion') and since <= parse_time(line['timestamp']) < until and (not rest or 'text' in line or json.dumps(said['msg']) in rest) \
                and (not claims or claim in claims) and (not form or bool(re.search(form[2], claim)) != bool(form[1]))

        return sorted(filter(asked, lines), key=lambda line: line['timestamp'], reverse=newest)[:first]
    return read


def stops_faults():
    """What is wrong with the verdict and the list of stops, tried on invented days."""
    claim, at = 'legion-web-web-7-tester', '2030-01-01T10:00:00Z'
    said = lambda message, when='10:00:00', **more: log(when, message, claim=claim, **more)
    ended = lambda cause, turn, when='10:00:00', life=1: said(ENDED_WORK, when, cause=cause, turn=turn, generation=life)
    launched = lambda when, life: said(LAUNCHED, when, generation=life, incarnation=f'u/{life}')
    interrupted = lambda when, life=1: said(TURN_V2, when, reason='interrupted', generation=life, turn='t')
    halted = said(TURN_V2, reason='stopped', generation=1, turn='t')
    retired = said(RETIRED, '10:00:00.100', relaunchCycle=2)
    failed = said(FAILED[0], '10:00:00.200', cause='prompt_retires_exhausted', why='prompt retirements ran out')
    somebody, cut = ended('its claim was stopped', True), ended('its turn showed no progress for 1h0m0s', True)
    before = {'turns': [said(COUNTED, '09:59:00')]}
    shown = lambda *rows, last=None, who=claim: {'pods': {f'{who} {at}': {'pod_last': last, 'agent': [
        {'timestamp': f'2030-01-01T{when}Z', 'pod': 'p', 'text': text} for when, text in rows]}}}
    work = lambda *texts, **more: shown(*(('09:59:00', text) for text in texts), **more)
    wants = {
        'no stop': ('PASS', case()),
        'a person stops a turn': ('PASS', case(somebody, said('api: operator request', '09:59:58', route='POST /claims/{token}/stop'))),
        'a person suspends a turn': ('PASS', case(ended('it was suspended (operator)', True), said(OLDER_SUSPENDED, by='operator'))),
        'a person cancels a turn': ('PASS', case(halted, said('api: the operator cancelled a turn of an agent', turn='t'))),
        'Dispatch cuts a turn': ('PASS', case(said(CUT, reason='WEB-7 was cancelled'), ended('the daemon ended its session', True))),
        'a pod that ended in a turn': ('PASS', case(ended('its pod was replaced', True), launched('10:02:00', 2), interrupted('10:04:00'))),
        'a pod that ended in a turn, and the agent failed for it': ('PASS', case(
            ended('the kubelet evicted the pod for memory', True), said(FAILED[0], '10:00:00.200', cause='died', why='deaths ran out'))),
        'an end between turns, and a person stops the next life': ('PASS', case(
            ended('it ran an older plugin and was started again', False), ended('it was suspended (operator)', True, '10:00:01', 2))),
        'an agent that failed after its turn had ended': ('PASS', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V1[0], '09:58:00'), said(TURN_V1[1], '09:59:00')])),
        'an agent that failed after a turn of Legion v2, as its pod shows too': ('PASS', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:55:00')], **work('tester: agent_start', 'tester: agent_end'))),
        "an agent that failed after a turn of Legion v2, and its pod's log lacks only an earlier one": ('PASS', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:51:00'), said(TURN_V2, '09:55:00')], **shown(('09:54:59', 'tester: agent_end')))),
        'an agent that never started': ('PASS', case(said(FAILED[0], cause=NEVER_RAN, why='no image'))),
        'a notice about a worker that the daemon keeps': ('PASS', case(
            said("supervise: the far side keeps answering the pending task's sends with a failure; the issue's architect is told"))),
        'an end between two starts': ('PASS', case(
            launched('09:00:00', 1), said(DISPLACED, cause='its pod was replaced', incarnation='u/1'), launched('10:01:00', 2))),
        'stopped by a count': ('FAIL', case(retired, failed, **before)),
        'failed by a count, and no other line': ('FAIL', case(failed, **before)),
        'started again by a count': ('FAIL', case(retired, **before)),
        'a count, and looks that found nothing': ('FAIL', case(retired, probes_found=20, **before)),
        'the daemon ends a turn': ('FAIL', case(cut, **before)),
        'the daemon ends a turn of a task': ('FAIL', case(said(ENDED_WORK, cause='its turn showed no progress for 1h', turn=False, taskTurn=True), **before)),
        'a process that died, and a later line that tells of its turn': ('FAIL', case(
            said(GONE, generation=1), ended('its turn showed no progress for 1h', True, '10:00:00.500'), **before)),
        'the daemon cuts a turn for its own reason': ('FAIL', case(said(CUT, reason='its turn is too long'), **before)),
        'a failure ends a turn': ('FAIL', case(ended('its claim failed: "x"', True), **before)),
        'the controller suspends a turn': ('FAIL', case(ended('it was suspended (controller)', True), **before)),
        'the controller suspends a turn, and the line names it': ('FAIL', case(said(OLDER_CUT, by='controller'), **before)),
        'the controller stops a turn': ('FAIL', case(somebody, said('api: the controller stopped an agent', '10:00:03'), **before)),
        'the process is lost in a turn, and nobody asked for it': ('UNKNOWN', case(
            said(GONE, incarnation='u/1'), ended('the process died: "process not found"', True), **before)),
        'a turn stopped, and a person stops the next life': ('UNKNOWN', case(
            launched('09:00:00', 1), somebody, launched('10:00:01', 2), said('api: operator request', '10:00:02', route='POST /claims/{token}/stop'), **before)),
        'an agent that failed, and nothing tells of its turn': ('UNKNOWN', case(said(FAILED[0], cause='provider_error'))),
        'the controller cancels a turn': ('FAIL', case(halted, said('api: the controller cancelled a turn of an agent', turn='t'), **before)),
        'somebody stops a turn': ('UNKNOWN', case(somebody)),
        'somebody stops a turn, ten minutes after a person stopped one': ('UNKNOWN', case(
            somebody, said('api: operator request', '09:50:00', route='POST /claims/{token}/stop'))),
        'an end between turns, and somebody stops the next life': ('UNKNOWN', case(
            ended('it ran an older plugin and was started again', False), ended('its claim was stopped', True, '10:00:01', 2))),
        'a turn cut for no reason': ('UNKNOWN', case(said(CUT))),
        'the daemon ends a turn and does not say why': ('UNKNOWN', case(ended('the daemon ended its session', True))),
        'somebody cancels a turn of Legion v2': ('UNKNOWN', case(halted)),
        'somebody cancels a turn of Legion v2, and its pod ends later': ('UNKNOWN', case(halted, ended('its pod was replaced', False, '11:00:00'))),
        'an interrupted turn that nothing explains': ('UNKNOWN', case(interrupted('10:04:00'))),
        'an interrupted turn after the end of an earlier life': ('UNKNOWN', case(
            ended('its pod was replaced', True), launched('10:01:00', 2), interrupted('10:04:00', 2))),
        'two starts and no end between them': ('UNKNOWN', case(launched('09:00:00', 1), launched('10:01:00', 2))),
        'an agent that failed while its pod shows an open turn': ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), **work('tester: agent_start', 'tester: tool_execution_start execute'))),
        'an agent that failed while the daemon shows an open turn': ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V1[0], '09:59:00')])),
        'an agent that failed after a turn of Legion v2, and its pod has no log': ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:55:00')])),
        "an agent that failed after a turn of Legion v2, and its pod's log stops before it": ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:55:00')], **work(last='2030-01-01T09:00:00Z'))),
        "an agent that failed after a turn of Legion v2, and its pod's log ends with an older one": ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:55:00')], **shown(('09:51:00', 'tester: agent_end')))),
        "an agent that failed after two short turns of Legion v2, and its pod's log has only the first": ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:58:30'), said(TURN_V2, '09:59:10')], **shown(('09:58:29', 'tester: agent_end')))),
        "an agent that failed after its launcher died in a turn of Legion v2": ('UNKNOWN', case(
            said(FAILED[0], cause='provider_error'), turns=[said(TURN_V2, '09:59:10')], **shown(('09:59:09', 'tester: agent_end _interrupted')))),
        'a stop that names no agent': ('UNKNOWN', case(log('10:00:00', RETIRED))),
        'a cause with new words': ('UNKNOWN', case(ended('the moon was full', False))),
        'a hole in the log': ('UNKNOWN', case(probes_found=27)),
        'no line at all': ('UNKNOWN', case(probes_found=0, boots=[])),
        'something that the reading missed': ('UNKNOWN', case(missing=['a page of the log did not come'])),
        'no start of the daemon': ('UNKNOWN', case(boots=[])),
        'a start of Legion v1': ('UNKNOWN', case(boots=[log('00:00:00', STARTED)])),
        'a second start in one pod that names no role': ('UNKNOWN', case(boots=[*boot(ROLE_NAMES), log('05:00:00', STARTED)])),
        'a stop by a count before its role moved': ('PASS', case(retired, failed, boots=boot(['planner']) + boot(ROLE_NAMES, '10:30:00'), **before)),
        'a stop by a count after its role moved, and before another did': ('FAIL', case(
            retired, failed, boots=boot(['planner', 'tester']) + boot(ROLE_NAMES, '10:30:00'), **before)),
        'a stop by a count between a move back and the next move': ('PASS', case(
            retired, boots=boot(ROLE_NAMES) + boot(['planner'], '09:00:00') + boot(ROLE_NAMES, '11:00:00'), **before)),
        'a role that moved before the time that was read': ('UNKNOWN', case(boots=boot(ROLE_NAMES, '2029-12-25T00:00:00'))),
        'a role of its own that did not move': ('UNKNOWN', case(log('09:00:00', LAUNCHED, claim='legion-web-web-8-clean-tester'))),
        'a controller that did not move': ('UNKNOWN', case(
            log('09:00:00', LAUNCHED, claim='legion-web-controller'), boots=boot(ROLE_NAMES[:-1]))),
        'a controller that a person starts': ('PASS', case(boots=boot(ROLE_NAMES[:-1]))),
        'no unread message': ('UNKNOWN', case(unread=[])),
        'an unread message before the role moved': ('UNKNOWN', case(unread=[unread(sent='2029-12-31T23:00:00Z')])),
        'a message between two turns': ('UNKNOWN', case(unread=[unread(('04:59:50', 'planner: agent_end'))])),
        'a message that another agent of the pod had in a tool call': ('UNKNOWN', case(unread=[unread(('04:59:50', 'tester: tool_execution_start bash'))])),
        'a message that could be read after five minutes': ('UNKNOWN', case(unread=[unread(
            ('04:59:50', 'planner: tool_execution_start bash'), ('05:05:00', 'planner: tool_execution_start read'))])),
        'a turn that ended nine minutes after the message': ('UNKNOWN', case(unread=[unread(ended='2030-01-01T05:09:00Z')])),
        'a turn with an unread message that a person stopped': ('UNKNOWN', case(unread=[unread(reason='stopped')])),
        'an agent that began before the move and works on the older way': ('UNKNOWN', case(launched('00:00:00', 1), v1=[said(TURN_V1[1], '03:00:00')])),
        'an agent that started again after its last turn of the older way': ('PASS', case(launched('03:00:01', 2), v1=[said(TURN_V1[1], '03:00:00')])),
        'an agent that ended after its last turn of the older way': ('PASS', case(
            said(ENDING, '03:00:01', reason='WEB-7 was cancelled'), v1=[said(TURN_V1[1], '03:00:00')])),
        'a turn with an unread message that never ended': ('UNKNOWN', case(unread=[unread(ended=None)])),
        'an agent that started again with the message unread': ('UNKNOWN', case(log('05:07:00', LAUNCHED, claim='legion-web-web-9-planner', generation=1))),
    }
    watched = {
        'one role moved': ('WATCHED', case(boots=boot(['tester']), unread=[])),
        'the daemon ends a turn': ('FAIL', case(cut, **before)),
        'a hole in the log': ('UNKNOWN', case(probes_found=27)),
        'nothing was read': ('UNKNOWN', case(probes=1, probes_found=0)),
    }
    faults = []
    for watch, rows in ((False, wants), (True, watched)):
        for what, (want, read) in rows.items():
            report, got, _ = judge_stops(read, watch)
            if got != want:
                faults.append(f"stops{' --watch' * watch}, {what}: {got}, want {want}\n" + '\n'.join(report))
    for what, want, read in (('no agent', 'PASS', case(unread=[])), ('a role on Legion v1', 'UNKNOWN', case(unread=[], boots=boot(['tester'])))):
        if (got := judge_stops(read, paused=True)[1]) != want:
            faults.append(f'stops --paused, {what}: {got}, want {want}')
    begun = {'turns': [said(TURN_V1[0], '09:40:00'), said(TURN_V1[0], '09:58:00'), said(TURN_V1[1], '09:59:00'), said(TURN_V1[1], '09:59:00', sequence=4)]}
    idle, controller = said(OLDER_SUSPENDED, by='released', reason="the issue's pod has been idle"), 'legion-web-controller'
    long = log('10:00:00', ENDED_WORK, claim=controller, cause='its turn stayed open longer than 1h', turn=True)
    for what, read, want in (
            ('one stop that two files hold', case(retired, failed, failed), '1 stops because of a count of messages, 1 of them for good'),
            ('a stop because of a count and no turn', case(retired), '0 turns ended by the controller'),
            ('a process that the daemon replaced', case(said(REPLACED[0])), f'STOPPED {at} {claim} by the daemon'),
            ('a stop for good', case(retired, failed), f'STOPPED {at} {claim} by a count of messages, and it stays stopped'),
            ('the messages before a stop', case(retired, **before), 'before: 1 messages counted as failures'),
            ('a stop that is allowed', case(idle), f'STOPPED {at} {claim} by the daemon: the issue'),
            ('a stop between turns that only the order tells',
             case(launched('09:00:00', 1), said('api: the controller stopped an agent'), launched('10:01:00', 2)),
             f'STOPPED {at} {claim} by the controller: the controller stopped an agent'),
            ('the turns of ten minutes', case(idle, **begun), 'before: 1 turns started, 1 ended'),
            ('a stopped turn that two readings hold',
             case(halted, turns=[halted], **work('tester: agent_start', 'tester: tool_execution_start execute', 'tester: agent_end cancelled')),
             'before: 1 turns started, 1 ended; 1 tool calls (execute 1)'),
            ('the work of another agent', case(cut, **work('tester: agent_start', 'tester: tool_execution_start edit', 'planner: tool_execution_start read')),
             'before: 1 turns started, 0 ended; 1 tool calls (edit 1)'),
            ('the work of a controller', case(long, **work('agent_start', 'tool_execution_start read', 'agent_end _other', who=controller)),
             'before: 1 turns started, 1 ended; 1 tool calls (read 1)'),
            ('a quiet agent', case(cut, **work(last='2030-01-01T09:00:00Z')),
             'before: nothing: no turn and no tool call, and the last line of its pod is of 2030-01-01T09:00:00Z'),
            ('an agent without a log', case(cut), f'UNKNOWN what {claim} did before {at} is not in the logs'),
            ('a launch that was refused', case(said(FAILED[0], cause=NEVER_RAN)), 'before: it never started')):
        report, _, listed = judge_stops(read)
        if want not in '\n'.join(report + listed):
            faults.append(f'stops, {what}: no line says "{want}":\n' + '\n'.join(report + listed))
    if listed := judge_stops(case(said(ENDING, reason='its work left', state='queued', process=False)))[2]:
        faults.append('stops, an end of an agent that had no process is in the list:\n' + '\n'.join(listed))
    daily = [log(f'2030-01-{1 + hour // 24:02}T{hour % 24:02}:00:00', TURN_V2, claim=claim, generation=1, turn=str(hour)) for hour in range(0, 168, 6)]
    days = [*boot(ROLE_NAMES), *daily, log('2030-01-07T23:30:00', TURN_V2, claim=claim), idle,
            log('10:55:00', TURN_V2, claim=claim), said(FAILED[1], '11:00:00', cause='died'),
            log('10:55:00', '', pod='legion-web-web-7') | {'container': 'roles', 'text': 'tester: agent_end'},
            log('04:59:50', '', pod='legion-web-web-9') | {'container': 'roles', 'text': 'planner: tool_execution_start bash'},
            log('05:12:00', TURN_V2, claim='legion-web-web-9-planner')]
    logs = type('', (), {'read': staticmethod(stored(days))})
    message = ('legion-web-web-9-planner', parse_time('2030-01-01T05:00:00Z'))
    report, got, listed = judge_stops(read_stops(logs, 'web', None, parse_time('2030-01-01T00:00:00Z'), parse_time('2030-01-08T00:00:00Z'), [message]))
    if got != 'PASS' or len(listed) != 4:
        faults.append(f'stops, seven days read from a log: {got} with {len(listed)} lines about stops, want PASS with 4\n' + '\n'.join(report + listed))
    early = [*boot(['tester'], '2029-12-20T00:00:00'), *boot(ROLE_NAMES, '2029-12-31T00:00:00')]
    logs = type('', (), {'read': staticmethod(stored(early + daily))})
    got = roles_at_starts(read_stops(logs, 'web', None, parse_time('2030-01-01T00:00:00Z'), parse_time('2030-01-08T00:00:00Z'))['boots'])
    if got != [(parse_time('2029-12-31T00:00:00Z'), list(ROLE_NAMES))]:
        faults.append(f'stops, the starts of the daemon before the days: {got}, want the last one, with every role')
    other = [log('06:00:00', TURN_V1[1], claim='legion-web-web-3-clean-tester'), log('2029-12-31T00:00:00', TURN_V1[1], claim='legion-web-web-4-tester')]
    logs = type('', (), {'read': staticmethod(stored(days + other + [log('06:00:00', TURN_V1[1], claim='legion-web-web-5-tester')]))})
    report, got, _ = judge_stops(read_stops(logs, 'web', None, parse_time('2030-01-01T00:00:00Z'), parse_time('2030-01-08T00:00:00Z'), [message]))
    if got != 'UNKNOWN' or [line for line in report if 'still on' in line] != [
            '  UNKNOWN legion-web-web-5-tester is still on Legion v1: it had a turn at 2030-01-01T06:00:00Z, after its role moved, and did not start again since']:
        faults.append(f'stops, an agent that works on the older way, read from a log: {got}\n' + '\n'.join(report))
    late = [*boot([]), *boot(ROLE_NAMES, '2030-01-07T20:00:00'), log('2030-01-07T23:30:00', TURN_V2, claim=claim)]
    read = read_stops(type('', (), {'read': staticmethod(stored(late))}), 'web', None, parse_time('2030-01-01T00:00:00Z'), parse_time('2030-01-08T00:00:00Z'))
    if (read['since'], read['probes'], read['probes_found']) != ('2030-01-07T20:00:00Z', 1, 1):
        faults.append(f"stops, a project that moved four hours ago: read from {read['since']}, {read['probes_found']} of {read['probes']} looks, want one from the move")
    with tempfile.TemporaryDirectory() as scratch:
        for what, text, want in (('the stop', json.dumps(failed), 0), ('no such stop', json.dumps(retired), 2),
                                 ('a stop for another reason', json.dumps(said(FAILED[0], '10:00:00.200', cause='died')), 2), ('a broken line', '{', 2), ('no file', None, 2)):
            kept = pathlib.Path(scratch, what)
            if text is not None:
                kept.write_text(text)
            with contextlib.redirect_stdout(io.StringIO()):
                got = judge_saved([kept], [f'{claim}@{at}'])
            if got != want:
                faults.append(f'saved, {what}: exit {got}, want {want}')
    return faults


def projects_faults():
    """What is wrong with the reading and the verdict of projects, tried on invented projects."""
    claim = 'legion-web-web-7-tester'
    since, until = parse_time('2030-01-01T00:00:00Z'), parse_time('2030-01-08T00:00:00Z')
    report = {'at': '2030-01-01T11:00:00Z', 'issue': 'WEB-7', 'task': 't', 'result': 'passed', 'handoff': False}
    agent = {'claim': claim, 'started': '2030-01-01T09:00:00Z', 'agents': 1, 'program': 'claude', 'report': report,
             'first': log('11:00:00', TURN_V2, claim=claim), 'last': log('11:00:00', TURN_V2, claim=claim)}
    v1, idle = agent | {'last': log('11:00:00', TURN_V1[1], claim=claim)}, agent | {'first': None, 'last': None}
    roles, few = {role: agent for role in ROLE_NAMES}, [role for role in ROLE_NAMES if role != 'tester']
    daemon = lambda tester=agent, **changed: {
        'name': 'web', 'missing': [], 'since': show(since), 'until': show(until), 'pod': 'p', 'image': 'i', 'started': show(since), 'version': '50.0.0',
        'commit': 'c' * 40, 'setting': list(ROLE_NAMES), 'roles': roles | {'tester': tester}, 'boots': boot(ROLE_NAMES), 'probes': 28, 'probes_found': 28,
        'controller': 'daemon', 'moves': {role: show(since) for role in ROLE_NAMES}, **changed}
    faults = []
    for what, want, watch, read in (
            ('every role moved', 'PASS', 'WATCHED', daemon()),
            ('every role moved, one without work', 'UNKNOWN', 'UNKNOWN', daemon(roles={role: agent for role in few})),
            ('a person starts the controller', 'PASS', 'WATCHED', daemon(
                controller='operator', setting=ROLE_NAMES[:-1], boots=boot(ROLE_NAMES[:-1]), roles={role: agent for role in ROLE_NAMES[:-1]})),
            ('a controller that did not move', 'FAIL', 'WATCHED', daemon(
                setting=ROLE_NAMES[:-1], boots=boot(ROLE_NAMES[:-1]), roles=roles | {'controller': v1})),
            ('Legion v1', 'FAIL', 'WATCHED', daemon(setting=[], boots=[log('00:00:00', STARTED)], roles={'tester': v1})),
            ('one role left', 'FAIL', 'WATCHED', daemon(v1 | {'report': None}, setting=few, boots=boot(few))),
            ('an agent that did not start again', 'FAIL', 'FAIL', daemon(v1)),
            ('a role without an accepted report', 'FAIL', 'FAIL', daemon(agent | {'report': None})),
            ('only a report of the older form', 'FAIL', 'FAIL', daemon(agent | {'report': report | {'handoff': True}})),
            ('a fault, and an image without a commit', 'FAIL', 'FAIL', daemon(v1, commit=None)),
            ('a daemon older than the setting', 'FAIL', 'UNKNOWN', daemon(boots=[log('00:00:00', STARTED)], roles={'tester': v1})),
            ('a second start of the daemon, with the new setting', 'PASS', 'WATCHED', daemon(boots=boot(few) + boot(ROLE_NAMES, '01:00:00'))),
            ('a controller without a report', 'PASS', 'WATCHED', daemon(roles=roles | {'controller': agent | {'report': None}})),
            ('an image without a commit', 'UNKNOWN', 'UNKNOWN', daemon(commit=None)),
            ('an image without a version', 'UNKNOWN', 'UNKNOWN', daemon(version=None)),
            ('no role with work', 'UNKNOWN', 'UNKNOWN', daemon(roles={})),
            ('a hole in the log', 'UNKNOWN', 'UNKNOWN', daemon(probes_found=27)),
            ('a start that the log does not hold', 'UNKNOWN', 'UNKNOWN', daemon(boots=[])),
            ('an agent without a turn', 'UNKNOWN', 'UNKNOWN', daemon(idle)),
            ('no daemon', 'UNKNOWN', 'UNKNOWN', {'name': 'web', 'missing': ['0 daemons run, want one'], 'roles': {}})):
        for got, wanted in ((judge_project(read), want), (judge_project(read, watch=True), watch)):
            if got[1] != wanted:
                faults.append(f'projects, {what}: {got[1]}, want {wanted}\n' + '\n'.join(got[0]))
    if 'tester       v2  had no work' not in '\n'.join(judge_project(daemon(roles={role: agent for role in few}))[0]):
        faults.append('projects: the report does not name the role without work')
    for what, want, read in (('no agent', 'PASS', daemon(roles={})), ('a role on Legion v1', 'FAIL', daemon(roles={}, setting=few, boots=boot(few)))):
        if (got := judge_project(read, paused=True)[1]) != want:
            faults.append(f'projects --paused, {what}: {got}, want {want}')
    pod = lambda name, image, box='roles', phase='Running': {'metadata': {'name': name}, 'status': {'phase': phase}, 'spec': {'containers': [{'name': box, 'image': image}]}}
    label, legion = 'org.opencontainers.image.', 'ghcr.io/x/legion'
    built = {'new': {label + 'base.name': legion, label + 'base.digest': 'sha256:new'}, 'old': {label + 'base.name': legion, label + 'base.digest': 'sha256:old'},
             'own': {label + 'version': '1.0.0', label + 'revision': 'old'}, 'other': {label + 'base.name': 'ubuntu', label + 'version': '26.04'}}
    pods = [pod('a', 'new'), pod('b', 'old'), pod('c', 'own'), pod('d', 'other'), pod('e', 'old', 'controller'), pod('f', 'old', 'cache'), pod('g', 'old', phase='Succeeded'), pod('h', 'gone')]

    def labels(image):
        if image not in built:
            raise Unread('no such image')
        return built[image]

    run_of = releases_of(pods, legion, labels, lambda image: {'version': None, 'commit': image.partition(':')[2]}, lambda commit: commit == 'old')
    said = '\n'.join(judge_project(daemon(agents=run_of, first='v2.0.0'))[0])
    for want in ('6 pods of its agents run: 2 from no version (commit old), 2 from a release that its image does not say',
                 '3 of these 6 pods are older than v2.0.0, so their agents keep the older way until the pod is replaced; whether 2 are is not known'):
        if want not in said:
            faults.append(f'projects, the releases of the pods: no line says "{want}":\n{said}')
    controller, many = 'legion-web-controller', [f'legion-web-web-{number}-reviewer' for number in range(1, 11)]
    lines = [log('2029-12-20T00:00:00', LAUNCHED, claim=controller), log('2029-12-20T00:01:00', TURN_V1[1], claim=controller),
             log('03:00:00', TURN_V1[1], claim=controller), log('04:00:00', TURN_V2, claim='legion-web-web-7-clean-tester-2')]
    lines += [log(f'1{number}:00:00', message, claim=each) for number, each in enumerate(many) for message in (LAUNCHED, TURN_V2)][:-1]
    planners = [f'legion-web-web-{number}-planner' for number in (20, 21)]
    lines += [log('2029-12-30T00:00:00', LAUNCHED, claim=each) for each in (*planners, 'legion-web-web-20-merger')]
    lines += [log(f'0{number}:00:00', TURN_V2, claim=each) for number, each in enumerate(planners, 2)]
    builders = [f'legion-web-web-{number}-implementer' for number in (30, 31)]
    lines += [log('2029-12-01T00:00:00', LAUNCHED, claim=each) for each in builders]
    lines += [log(f'0{number}:00:00', TURN_V2, claim=each) for number, each in enumerate(builders, 2)]
    step = {'agent': many[0], 'report': 'It works.', 'ended_at': '2030-01-02T00:00:00Z', 'task': 'mine', 'result': 'passed'}
    steps = {'WEB-1': [step | {'ended_at': '2029-12-31T00:00:00Z', 'task': 'earlier'}, step | {'ended_at': None, 'task': 'open'},
                       step | {'report': None, 'task': 'no report'}, step | {'agent': claim, 'task': 'of another agent'},
                       step | {'report': '1fea1419-ae40-43d5-8e24-82cfc6be7c76', 'task': 'older form'}, step]}
    steps['WEB-20'] = [step | {'agent': planners[0], 'task': 'planned'}]
    steps['WEB-30'] = [step | {'agent': builders[0], 'task': 'built'}]
    ask, moves = lambda issue: steps.get(issue, []), dict.fromkeys(ROLE_NAMES, since)
    moved_late = read_roles(stored(lines), 'web', since, until, moves | {'reviewer': parse_time('2030-01-01T18:30:00Z'), 'planner': parse_time('2030-01-03T00:00:00Z')}, {}, ask)
    got = read_roles(stored(lines), 'web', since, until, moves, {}, ask)
    for what, have, want in (
            ('the roles with work', sorted(got), ['clean-tester', 'controller', 'implementer', 'planner', 'reviewer']),
            ('the start of a controller from before the days', got['controller']['started'], '2029-12-20T00:00:00Z'),
            ('its way', got['controller']['last']['jsonPayload']['msg'], TURN_V1[1]),
            ('the newest reviewer that had a turn', got['reviewer']['claim'], many[8]),
            ('the report of the oldest of ten reviewers', (got['reviewer']['report'] or {}).get('task'), 'mine'),
            ('the report of a planner from before the days that had not the newest turn', (got['planner']['report'] or {}).get('task'), 'planned'),
            ('the report of an agent whose start the logs no longer hold', (got['implementer']['report'] or {}).get('task'), 'built'),
            ('a role that started before the days and had no work in them', 'merger' in got, False),
            ('a role that had its last work before its move', 'planner' in moved_late, False),
            ('the report of a role that moved after its work of that day', (moved_late['reviewer']['report'] or {}).get('ended_at', 'mine'), 'mine')):
        if have != want:
            faults.append(f'projects, {what}: {have}, want {want}')
    six = [f'web{number}' for number in range(PROJECTS)]
    for names, verdicts, watch, want in (
            (six, ['PASS'] * 6, False, 'PASS'), (six, ['PASS'] * 5 + ['UNKNOWN'], False, 'UNKNOWN'), (six, ['UNKNOWN'] * 5 + ['FAIL'], False, 'FAIL'),
            (six[:1], ['PASS'], False, 'UNKNOWN'), (six[:1], ['WATCHED'], True, 'WATCHED'), (six[:1], ['UNKNOWN'], True, 'UNKNOWN')):
        if whole_of(names, verdicts, watch) != want:
            faults.append(f'{len(names)} projects with {verdicts}: {whole_of(names, verdicts, watch)}, want {want}')
    return faults


def words_gone(source):
    """The log words that this query looks for and that the daemon's source beside it no longer writes."""
    text = '\n'.join(path.read_text() for path in source.rglob('*.go') if not path.name.endswith('_test.go'))
    older = (*FAILED, OLDER_SUSPENDED, OLDER_CUT, OLDER_HEAD)
    now = (STARTED, ROLES, *TURN_V1, TURN_V2, COUNTED, LAUNCHED, *(words for words in STOPS if words not in older), 'supervise: claim ', NEVER_RAN,
           'prompt_retires_exhausted', *(words for words, _ in CAUSES[:12]), 'api: operator request', ' cancelled a turn of an agent', 'the legion label was removed')
    return [f'no source of the daemon writes {word!r} any more' for word in now if word not in text]


def self_test():
    source = pathlib.Path(__file__).resolve().parents[2] / 'packages/daemon/internal'
    faults = stops_faults() + projects_faults() + (words_gone(source) if source.is_dir() else [])
    for fault in faults:
        print(f'self-test: {fault}', file=sys.stderr)
    return not faults


def whole_of(names, verdicts, watch):
    """The verdict over all projects. Without --watch, fewer projects than the check names are never a pass."""
    if 'FAIL' in verdicts:
        return 'FAIL'
    if 'UNKNOWN' in verdicts or not watch and len(names) != PROJECTS:
        return 'UNKNOWN'
    return 'WATCHED' if watch else 'PASS'


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument('--self-test', action='store_true')
    commands = parser.add_subparsers(dest='command')
    for command in ('stops', 'projects'):
        each = commands.add_parser(command, allow_abbrev=False)
        each.add_argument('--logs', required=True, metavar='PROJECT', help='the Google Cloud project with the logs')
        each.add_argument('--cluster', required=True, help='the cluster of the daemons')
        each.add_argument('--namespace', required=True)
        each.add_argument('--save', required=True, type=pathlib.Path, help='a new directory for what was read and the report')
        each.add_argument('--days', type=int, default=DAYS, help='how many days back to look for the moves, and what to read of a role that has not moved')
        each.add_argument('--until', type=parse_time, help='the end of the days, such as 2030-01-08T00:00:00Z (default: now)')
        each.add_argument('--watch', action='store_true', help='look at some projects or roles alone: a good result is WATCHED, which is not the result of the check')
        each.add_argument('--paused', action='append', default=[], metavar='NAME', help='a project that a person has paused, which needs no work since its move')
        each.add_argument('names', nargs='+', metavar='NAME[=CLUSTER]' if command == 'stops' else 'NAME[=CONTEXT]',
                          help='a project in small letters, and where its agents run in another cluster, that cluster or its context')
    commands.choices['stops'].add_argument('--unread', action='append', default=[], metavar='CLAIM@TIME', help='an agent, and when a message to it was '
                                           'sent that it left unread for ten minutes of a turn: the check wants one for each project')
    commands.choices['projects'].add_argument('--context', required=True, help="kubectl's context for the cluster")
    commands.choices['projects'].add_argument('--sends-reports', metavar='COMMIT', help='the first release whose pods can run an agent the new way, '
                                              'as a tag or a commit of this checkout: count the pods that are older')
    saved = commands.add_parser('saved', allow_abbrev=False)
    saved.add_argument('--want', action='append', required=True, metavar='CLAIM@TIME', help='a stop because of a count of messages that the files hold')
    saved.add_argument('files', nargs='+')
    asked = parser.parse_args()
    if not self_test():
        return 2
    if asked.self_test:
        print('self-test: each good case passed, and each planted fault got its verdict')
        return 0
    if asked.command is None:
        parser.error('name stops, projects or saved')
    if asked.command == 'saved':
        return judge_saved(asked.files, asked.want)
    names = [each.partition('=')[0] for each in asked.names]
    if len(set(names)) < len(names):
        parser.error('a project is named twice')
    if set(asked.paused) - set(names):
        parser.error('--paused names a project that is not read')
    messages_sent = [(claim, parse_time(sent)) for claim, _, sent in (each.partition('@') for each in getattr(asked, 'unread', []))]
    if any(CLAIM.fullmatch(claim) is None or CLAIM.fullmatch(claim)['project'] not in names for claim, _ in messages_sent):
        parser.error('--unread names an agent of no project that is read')
    if asked.save.exists():
        parser.error(f'{asked.save} exists: name a new directory')
    until = asked.until or dt.datetime.now(UTC).replace(microsecond=0)
    since = until - dt.timedelta(days=asked.days)
    asked.save.mkdir(parents=True)
    logs, verdicts, report = Logs(asked.logs, asked.cluster, asked.namespace), [], []

    def tell(lines):
        report.extend(lines)
        print('\n'.join(lines), flush=True)

    tell([f'{asked.command}: read at {show(dt.datetime.now(UTC))}, {asked.days} days to {show(until)}'])
    for each in asked.names:
        name, _, agents = each.partition('=')
        try:
            read = read_stops(logs, name, agents or None, since, until, [each for each in messages_sent if CLAIM.fullmatch(each[0])['project'] == name]) \
                if asked.command == 'stops' \
                else read_project(logs, name, asked.context, agents or None, asked.sends_reports, since, until)
            (asked.save / f'{name}.json').write_text(json.dumps(read, indent=1))
            lines, verdict, *listed = (judge_stops if asked.command == 'stops' else judge_project)(read, asked.watch, name in asked.paused)
        except (Unread, subprocess.SubprocessError, OSError, KeyError, TypeError, ValueError) as error:
            lines, verdict, listed = [f'UNKNOWN {name}: {type(error).__name__}: {error}'], 'UNKNOWN', []
        for stopped in listed:
            (asked.save / f'{name}-stopped.txt').write_text('\n'.join(stopped) + '\n')
        tell(lines)
        verdicts.append(verdict)
    whole = whole_of(names, verdicts, asked.watch)
    note = ': a watch, not the result of the check' if asked.watch else f', and the check wants {PROJECTS}' if len(names) != PROJECTS else ''
    compare = '. Compare these names with the six that the deployment has' if whole == 'PASS' else ''
    note += f"; named as paused: {', '.join(asked.paused)}" if asked.paused else ''
    tell([f"{whole} {len(names) - verdicts.count('UNKNOWN')} of {len(names)} projects read whole{note}: {', '.join(sorted(names))}{compare}"])
    (asked.save / 'report.txt').write_text('\n'.join(report) + '\n')
    return {'PASS': 0, 'WATCHED': 0, 'FAIL': 1, 'UNKNOWN': 2}[whole]


if __name__ == '__main__':
    sys.exit(main())
