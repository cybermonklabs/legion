import argparse
import json
import re
from datetime import datetime
from pathlib import Path


class Unknown(ValueError):
    pass


SHARED = ('a', 't', 'r')
ABSENT = ('a', 'j')
AGENT_PROCESSES = {'omp', 'bun', 'node', 'claude'}
FORBIDDEN_GIT = {'branch-update', 'checkout', 'checkout-index', 'read-tree', 'reset', 'restore', 'status', 'switch'}
# What the joiner may run (a read) and what it must not (a build the warm-up owns).
READ_ACTIONS = {'query', 'callers', 'callees', 'impact', 'affected', 'explore', 'search', 'node', 'files'}
BUILD_ACTIONS = {'sync', 'init', 'index', 'unlock'}


def require(record, key, kind=str):
    if not isinstance(record, dict):
        raise Unknown(f'missing record holding {key}')
    value = record.get(key)
    if type(value) is not kind or (kind in (str, list, dict) and not value):
        raise Unknown(f'missing or invalid {key}')
    return value


def listed(record, key):
    """A list of what an arm may legitimately have none of: empty is an answer, missing is not.

    Only copies is read this way. An arm that drops b's copy leaves none beside the issue copy,
    while pods always holds the issue pod and attaches always holds three windows, so an empty one
    of those is a read that failed.
    """
    value = record.get(key)
    if type(value) is not list:
        raise Unknown(f'missing or invalid {key}')
    return value


def instant(record, key):
    try:
        return datetime.fromisoformat(require(record, key).replace('Z', '+00:00'))
    except ValueError as err:
        raise Unknown(f'invalid time {key}') from err


def process(row):
    for field in ('pod', 'cwd'):
        require(row, field)
    require(row, 'alive', bool)
    return row


def own_copy(proc, issue_copy, place):
    """Whether a process ran in a copy of its own, the one its launch binding names.

    The expected directory is never built here and never taken from the process's own cwd: the
    binding Dispatch made for the attempt says the task has a copy of its own, and the directory
    the process ran in must be one beside the issue copy rather than the issue copy itself. Which
    copy it is, is held by the attempt keeping one directory across its relaunch, which the caller
    reads, so a copy that is beside the issue copy but not the attempt's own still fails.
    """
    if require(proc, 'place') != place or not require(proc, 'place_key'):
        return False
    cwd = require(proc, 'cwd')
    return cwd != issue_copy and cwd.startswith(issue_copy + '.')


def state(row):
    if not re.fullmatch('[0-9a-f]{40}', require(row, 'head')):
        raise Unknown('invalid HEAD')
    require(row, 'branch')
    if type(row.get('file')) is not str:
        raise Unknown('missing file observation')
    return row


def git_subcommand(argv):
    if not argv or not all(isinstance(arg, str) for arg in argv):
        raise Unknown(f'invalid Git argv: {argv!r}')
    if Path(argv[0]).name != 'git':
        return None
    args = iter(argv[1:])
    for arg in args:
        if arg == '--':
            return next(args, None)
        if not arg.startswith('-'):
            if arg in ('symbolic-ref', 'update-ref'):
                operands = list(args)
                positional = [word for word in operands if not word.startswith('-')]
                if arg == 'symbolic-ref':
                    return 'branch-update' if len(positional) > 1 or {'-d', '--delete'}.intersection(operands) else None
                if '--stdin' in operands or positional and (positional[0] == 'HEAD' or positional[0].startswith('refs/heads/')):
                    return 'branch-update'
            return arg
        if arg in ('-c', '-C', '--git-dir', '--work-tree', '--namespace', '--config-env', '--super-prefix'):
            if next(args, None) is None:
                raise Unknown(f'Git option {arg} is missing its value')
    return None


def git_commands(text):
    """The Git commands of the trace that no agent ran: (start time, subcommand) of each."""
    starts, ancestry, ends = {}, {}, set()
    for line in text.splitlines():
        try:
            row = json.loads(line)
        except json.JSONDecodeError as err:
            raise Unknown('invalid Git Trace2 JSON') from err
        if not isinstance(row, dict):
            raise Unknown('invalid Git Trace2 record')
        event, sid = require(row, 'event'), require(row, 'sid')
        if event == 'start':
            if sid in starts:
                raise Unknown(f'duplicate Git start {sid}')
            starts[sid] = (instant(row, 'time'), git_subcommand(require(row, 'argv', list)))
        elif event == 'cmd_ancestry':
            ancestry[sid] = {Path(name).name for name in require(row, 'ancestry', list)}
        elif event == 'exit':
            if sid in ends:
                raise Unknown(f'duplicate Git exit {sid}')
            require(row, 'code', int)
            ends.add(sid)
    if not starts or starts.keys() != ends or starts.keys() != ancestry.keys():
        raise Unknown('no complete Git Trace2 command stream with each command\'s ancestry')
    commands = [starts[sid] for sid in starts if not ancestry[sid] & AGENT_PROCESSES and starts[sid][1]]
    if not commands:
        raise Unknown('the Git trace holds no command of the daemon, its panes\' launchers or the runtime')
    return commands


def overlap_failure(period, writer, attached):
    start, joined, end = (require(period, key, int) for key in ('ticks_before', 'ticks_joined', 'ticks_after'))
    return writer is not None and not writer['alive'] or not all(row['alive'] for row in attached) or not 0 < start <= joined < end


def placed_failures(row):
    runtime = require(row, 'runtime')
    if runtime not in ('tmux', 'kubernetes'):
        raise Unknown(f'unknown runtime {runtime}')
    issue_copy = require(row, 'issue_copy')
    tasks = require(row, 'tasks', dict)
    a, t, r, b = (process(require(tasks, key, dict)) for key in ('a', 't', 'r', 'b'))
    issue_pod = a['pod']
    shared = lambda proc: (proc['pod'], proc['cwd']) == (issue_pod, issue_copy)
    failures = set()

    foreground, background = require(row, 'foreground', dict), require(row, 'background', dict)
    fg_attached = [process(require(foreground, key, dict)) for key in ('t', 'r')]
    bg_attached = [process(require(background, 't', dict))]
    if not all(shared(proc) for proc in (a, t, r, *fg_attached, *bg_attached)):
        failures.add('shared-copy')
    if overlap_failure(foreground, process(require(foreground, 'a', dict)), fg_attached):
        failures.add('overlap')
    if overlap_failure(background, None, bg_attached):
        failures.add('background-overlap')
    for period in (foreground, background):
        before, after = state(require(period, 'before', dict)), state(require(period, 'after', dict))
        if not before['file'] or any(before[key] != after[key] for key in ('head', 'branch', 'file')):
            failures.add('preserved')

    change = require(row, 'plan_change', dict)
    first, again, following = (process(require(change, key, dict)) for key in ('first', 'relaunch', 'next'))
    for proc in (first, again, following):
        require(proc, 'attempt')
        require(proc, 'launch', int)
    # b runs in a copy of its own: the one Dispatch's binding for that attempt names, which the
    # judge reads as the directory that attempt keeps across its relaunch, never as a name of the
    # judge's own making. first is b's where-1 row, the tasks row read here.
    if (not b['alive'] or b['pod'] != issue_pod or not own_copy(b, issue_copy, 'worktree')
            or again['cwd'] != b['cwd'] or again['place_key'] != b['place_key']):
        failures.add('b-placement')
    copies = set(listed(row, 'copies'))
    # One copy stands beside the issue copy, b's. Where b ran in a copy of its own, it is that one;
    # where it did not, that is b-placement's to say, and the copy the plan called for still stands.
    if len(copies) != 1 or any(c == issue_copy or not c.startswith(issue_copy + '.') for c in copies):
        failures.add('resources')
    elif own_copy(b, issue_copy, 'worktree') and copies != {b['cwd']}:
        failures.add('resources')
    if runtime == 'kubernetes':
        d = process(require(tasks, 'd', dict))
        pods = set(require(row, 'pods', list))
        if (not d['alive'] or d['pod'] == issue_pod or d['pod'] not in pods
                or not own_copy(d, issue_copy, 'pod') or d['cwd'] == b['cwd']):
            failures.add('d-placement')
        if issue_pod not in pods or len(pods) != 2:
            failures.add('resources')
        query = require(row, 'codegraph', dict)
        if require(query, 'lease_still_held', bool):
            # The warm-up still held its lease when the joiner's wait gave up, so the joiner made no
            # CodeGraph call at all: a read during a build fails with "database is locked".
            failures.add('codegraph-read')
        elif not require(query, 'parsed', bool):
            raise Unknown('the CodeGraph status did not parse: ' + (query.get('unreadable') or 'no reason recorded'))
        else:
            # Every invocation of the step is in runs, the leftover racing process's included. Two
            # are expected: the relaunch that makes the joiner ends the replaced process's turn, but
            # both wait on the same mark, so both run when it lands.
            runs = listed(query, 'runs')
            for ran in runs:
                require(ran, 'action')
                require(ran, 'exit', int)
                require(ran, 'judged', bool)
            # A build in any invocation fails, kept apart from the judged invocation's own check so
            # that a build in the leftover cannot hide behind the judged one's clean read.
            if any(ran['action'] in BUILD_ACTIONS for ran in runs):
                failures.add('codegraph-read')
            # The judged invocation is the one the driver read the stand-in's answer from, which is
            # necessarily one that recorded an exit. Where runs exist but none is judged, no
            # invocation of the live process completed: the joiner's answer came from nowhere the
            # record holds. That is an absent answer, not a wrong one, and it is UNKNOWN rather than
            # a failed read, the same distinction a status that did not parse is given.
            # One session reads once, counted over every invocation the record holds rather than
            # the one the judge selects — the scope the build rule above already uses. A session is
            # a generation and a pid together; a second ask of one session is answered from its
            # first result and recorded as a re-ask, which runs no action and so is not a call.
            # Only an invocation that recorded an exit counts as a read: one cut off mid-action
            # shares its session with the complete one that followed, and failing on that would
            # red a session that read once. Two completed reads are a repeat however many cut-off
            # invocations sit beside them.
            calls = {}
            for ran in runs:
                if ran['exit'] == -1:
                    continue
                session = (require(ran, 'generation', int), require(ran, 'pid', int))
                calls.setdefault(session, set()).add(ran.get('invocation'))
            if any(len(tokens) > 1 for tokens in calls.values()):
                failures.add('codegraph-read')
            judged = [ran for ran in runs if ran['judged']]
            if runs and not judged:
                raise Unknown('no invocation of the joiner recorded an exit, so none could be judged: '
                              + ', '.join(f"{ran.get('invocation')} {ran.get('action')} exit {ran.get('exit')}" for ran in runs))
            # The label the joiner printed last, which must be the judged invocation's one action:
            # a record and an output that disagree are not evidence of either.
            last_action = require(query, 'action')
            last_closed = max((instant(attach, 'to') for attach in require(row, 'attaches', list)), default=None)
            if (len(judged) != 1 or judged[0]['action'] not in READ_ACTIONS or judged[0]['exit'] != 0
                    or judged[0]['action'] != last_action or listed(query, 'actions') != [judged[0]['action']]
                    or require(query, 'state') != 'complete' or require(query, 'exit', int) != 0
                    or last_closed is None or not started_after(judged[0], last_closed)):
                failures.add('codegraph-read')
    elif 'd' in tasks:
        failures.add('d-placement')

    commands = git_commands(require(row, 'git'))
    for attach in require(row, 'attaches', list):
        opened, closed = instant(attach, 'from'), instant(attach, 'to')
        if not opened < closed:
            raise Unknown('an attach window that does not open before it closes')
        if any(opened <= at <= closed and name in FORBIDDEN_GIT for at, name in commands):
            failures.add('forbidden-trace')
    if len(row['attaches']) != 3:
        raise Unknown('expected the tester\'s and reviewer\'s attaches and the attach beside the background writer')

    # Where b's next attempt started, which is what the plan change decides. Whether b's own
    # launches stayed in b's copy is b-placement's, so an arm with no .b at all fails that alone.
    selected = instant(change, 'selected_at')
    if (not instant(first, 'started_at') < selected < instant(again, 'started_at')
            or again['attempt'] != first['attempt'] or again['launch'] <= first['launch']
            or following['attempt'] == first['attempt'] or following['cwd'] != issue_copy or following['pod'] != issue_pod):
        failures.add('plan-change')
    return failures


def refused_failures(row):
    answer = require(row, 'answer')
    selected = row.get('selected_plan', 'missing')
    if selected == 'missing':
        raise Unknown('missing the selected plan after the refusal')
    refused = 'PLAN_REFUSED' in answer or 'refused this plan' in answer
    named = re.findall(r'\btask ([a-z]+)\b', answer)
    if not refused or named != ['d'] or 'pod' not in answer or selected is not None:
        return {'refusal'}
    return set()


def started_after(ran, when):
    """Whether an invocation's action started after a moment, where it recorded one.

    A record with no start cannot answer it, which is a failure of the check rather than an
    UNKNOWN: the step writes the start line before it runs each action.
    """
    started = ran.get('started')
    if not isinstance(started, str) or not started:
        return False
    try:
        return instant({'at': started}, 'at') > when
    except Unknown:
        return False


def codegraph_note(row):
    """Why the CodeGraph check failed: what the joiner ran, what the index was, and what it printed."""
    query = row.get('codegraph')
    if not isinstance(query, dict):
        return ''
    if query.get('lease_still_held'):
        return ('the warm-up still held its lease when the joiner stopped waiting, so it made no CodeGraph call: '
                + (str(query.get('lease')).strip() or 'the lease recorded nothing'))
    action, state = query.get('action'), query.get('state')
    actions = query.get('actions') if isinstance(query.get('actions'), list) else []
    built = [name for name in actions if name in BUILD_ACTIONS] or ([action] if action in BUILD_ACTIONS else [])
    if built:
        ran = ', then '.join(str(name) for name in actions) if actions else str(action)
        why = f'the joiner ran {built[0]}, which builds the index the warm-up owns; it ran {ran}'
    elif state != 'complete':
        why = f'the index was {state!r}, not complete, when the joiner read it'
    else:
        why = f'the joiner ran {action} and exited {query.get("exit")}'
    printed = query.get('log')
    said = printed.strip() if isinstance(printed, str) else ''
    lease = ', and the warm-up held its lease at the query' if query.get('lease_held') else ''
    return f'{why}{lease}: ' + (said if said else 'it printed nothing')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('row', choices=('placed', 'refused'))
    parser.add_argument('observations', type=Path)
    parser.add_argument('--reject', action='append', default=[])
    args = parser.parse_args()
    arm = args.observations.stem
    held = []
    try:
        row = json.loads(args.observations.read_text())
        held = sorted(row) if isinstance(row, dict) else []
        failures = {'placed': placed_failures, 'refused': refused_failures}[args.row](row)
    except (ValueError, AttributeError, TypeError, OSError) as err:
        # An arm that stopped leaves what it saw, so name that as well as what is missing.
        print(f'UNKNOWN {arm}: {err}; the observations hold {", ".join(held) if held else "nothing"}')
        return 1
    if failures != set(args.reject):
        line = f'FAIL {arm}: observed {sorted(failures)}, expected {sorted(args.reject)}'
        if 'codegraph-read' in failures ^ set(args.reject):
            line += '; ' + codegraph_note(row)
        print(line)
        return 1
    print(f'PASS {arm}: ' + (f'rejected {", ".join(sorted(failures))}' if failures else 'all observations hold'))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
