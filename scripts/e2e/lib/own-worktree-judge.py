import argparse
import json
import re
from pathlib import Path


class Unknown(ValueError):
    pass


def require(record, key, kind=str):
    value = record.get(key)
    if type(value) is not kind or (kind in (str, list, dict) and not value):
        raise Unknown(f'missing or invalid {key}')
    return value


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
    starts, ends = {}, set()
    for line in text.splitlines():
        try:
            row = json.loads(line)
        except json.JSONDecodeError as err:
            raise Unknown('invalid Git Trace2 JSON') from err
        if not isinstance(row, dict):
            raise Unknown('invalid Git Trace2 record')
        event = require(row, 'event')
        if event not in ('start', 'exit'):
            continue
        sid = require(row, 'sid')
        if event == 'start':
            if sid in starts:
                raise Unknown(f'duplicate Git start {sid}')
            starts[sid] = git_subcommand(require(row, 'argv', list))
        else:
            if sid in ends:
                raise Unknown(f'duplicate Git exit {sid}')
            require(row, 'code', int)
            ends.add(sid)
    if not starts or starts.keys() != ends or not any(starts.values()):
        raise Unknown('no complete Git Trace2 command stream')
    return list(filter(None, starts.values()))


FORBIDDEN_GIT = {'branch-update', 'checkout', 'checkout-index', 'read-tree', 'reset', 'restore', 'status', 'switch'}
FORBIDDEN_WIRE = {'workspace-work', 'workspace-work-result', 'read-unpushed', 'read-unpushed-result'}


def attach_forbidden(attach):
    frames = require(attach, 'wire', list)
    starts = [row for row in frames if require(row, 'type') == 'launcher_start']
    replies = [row for row in frames if row['type'] == 'launcher_start_result']
    if (len(starts) != 1 or len(replies) != 1 or require(starts[0], 'id') != require(replies[0], 'id')
            or not require(replies[0], 'ok', bool)):
        raise Unknown('no unique successful launcher start and matching reply')
    git = set(git_commands(require(attach, 'git')))
    if 'fetch' not in git:
        raise Unknown('the attach trace did not see the real Git fetch')
    return bool(git & FORBIDDEN_GIT or {row['type'] for row in frames} & FORBIDDEN_WIRE)


def check_process(row):
    for field in ('pod', 'cwd', 'branch'):
        require(row, field)
    if not re.fullmatch('[0-9a-f]{40}', require(row, 'head')):
        raise Unknown('invalid worker HEAD')
    if type(row.get('file')) is not str:
        raise Unknown('missing file observation')
    require(row, 'alive', bool)


def workspace_failures(row):
    before, after, tester, reviewer, b, d, bg = (require(row, role, dict) for role in
                                                 ('before', 'after', 'tester', 'reviewer', 'b', 'd', 'background'))
    for proc in (before, after, tester, reviewer, b, d):
        check_process(proc)
    for role in ('before', 'after', 'tester'):
        check_process(require(bg, role, dict))
    failures = set()
    same = lambda a, z: (a['pod'], a['cwd']) == (z['pod'], z['cwd'])
    if not all(same(before, proc) for proc in (after, tester, reviewer, bg['before'], bg['after'], bg['tester'])):
        failures.add('shared-copy')
    for label, period, active in (('overlap', row, (before, after, tester, reviewer)),
                                  ('background-overlap', bg, (bg['before'], bg['after'], bg['tester']))):
        start, joined, end = (require(period, k, int) for k in ('ticks_before', 'ticks_joined', 'ticks_after'))
        if not all(proc['alive'] for proc in active) or not 0 < start <= joined < end:
            failures.add(label)
    for first, later in ((before, after), (bg['before'], bg['after'])):
        if not first['file'] or any(first[k] != later[k] for k in ('head', 'branch', 'file')):
            failures.add('preserved')
    if not b['alive'] or b['pod'] != before['pod'] or b['cwd'] == before['cwd']:
        failures.add('b-placement')
    if not d['alive'] or d['pod'] == before['pod']:
        failures.add('d-placement')
    attaches = require(row, 'attaches', list)
    if len(attaches) != 3:
        raise Unknown('expected tester, reviewer and background attach traces')
    for attach, worker, writer in zip(attaches, (tester, reviewer, bg['tester']), (before, before, bg['before'])):
        if attach_forbidden(attach) and same(worker, writer):
            failures.add('forbidden-trace')
    provision, request = require(row, 'provision', list), require(row, 'provision_request')
    if (provision[:2] != ['workspace-init', 'provision'] or '--checkout-ref' not in provision or
            '--request-id' not in provision or provision[provision.index('--request-id') + 1:] == [] or
            provision[provision.index('--request-id') + 1] != request or require(row, 'provision_exit', int) != 0):
        failures.add('provision')
    return failures


def mismatch_failures(row):
    subject, request, attempt = (require(row, key) for key in ('architect_subject', 'request', 'attempt'))
    events = require(row, 'events', list)
    failures = set()
    if not any(all(event.get(k) == v for k, v in {'subject': subject, 'request': request, 'attempt': attempt,
                                                  'state': 'failed', 'cause': 'checkout_mismatch'}.items()) for event in events):
        failures.add('checkout-fact')
    refs = require(row, 'containing_refs', list)
    if (require(row, 'before_pod') != require(row, 'after_pod') or require(row, 'worker_started', bool) or
            require(row, 'git_object') != require(row, 'requested_commit') or
            require(row, 'ancestor_exit', int) != 1 or require(row, 'requested_ref') in refs):
        failures.add('checkout-refusal')
    return failures


def drift_failures(row):
    old_repo, wanted = require(row, 'old_repo'), require(row, 'requested_repo')
    def is_origin(origin, repo):
        return origin.removesuffix('.git').endswith('/' + repo)
    if (old_repo == wanted or not is_origin(require(row, 'old_origin'), old_repo) or
            not is_origin(require(row, 'new_origin'), wanted) or
            not require(row, 'old_live', bool) or not require(row, 'old_gone', bool) or
            require(row, 'old_pod') == require(row, 'new_pod') or require(row, 'worker_pod') != require(row, 'new_pod') or
            require(row, 'provision_exit', int) != 0):
        return {'repository-drift'}
    return set()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('row', choices=('workspace', 'mismatch', 'drift'))
    parser.add_argument('observations', type=Path)
    parser.add_argument('--reject', action='append', default=[])
    parser.add_argument('--require-git')
    args = parser.parse_args()
    arm = args.observations.stem
    try:
        row = json.loads(args.observations.read_text())
        failures = {'workspace': workspace_failures, 'mismatch': mismatch_failures, 'drift': drift_failures}[args.row](row)
        if args.require_git:
            first_attach = require(row, 'attaches', list)[0]
            if args.require_git not in git_commands(require(first_attach, 'git')):
                raise Unknown(f'the {args.require_git} control did not reach Git Trace2')
    except (ValueError, AttributeError, TypeError, OSError) as err:
        print(f'UNKNOWN {arm}: {err}')
        return 1
    if failures != set(args.reject):
        print(f'FAIL {arm}: observed {sorted(failures)}, expected {sorted(args.reject)}')
        return 1
    print(f'PASS {arm}: ' + (f'rejected {", ".join(sorted(failures))}' if failures else 'all observations hold'))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
