import argparse
import hashlib
import json
import re
from pathlib import Path


MAX_NAME_LENGTH = 63
KEYED_POD_HASH_LENGTH = 24
NAME_HASH_LENGTH = 8


def dns_name(value, limit):
    slug = re.sub('-+', '-', re.sub('[^a-z0-9-]', '-', value.lower())).strip('-')
    if len(slug) <= limit:
        return slug
    return slug[:limit - 1 - NAME_HASH_LENGTH] + '-' + hashlib.sha256(value.encode()).hexdigest()[:NAME_HASH_LENGTH]


def keyed_pod_name(sandbox, issue, task):
    prefix = dns_name(sandbox, MAX_NAME_LENGTH - len('-pod-') - KEYED_POD_HASH_LENGTH) + '-pod-'
    return prefix + hashlib.sha256(f'{issue}\0{task}'.encode()).hexdigest()[:KEYED_POD_HASH_LENGTH]


ISSUE_COPY = '/legion/workspaces/tmux/tmux/place-1'
ISSUE_SANDBOX = 'legion-place-place-1'
TASK_SANDBOX = keyed_pod_name(ISSUE_SANDBOX, 'PLACE-1', 'task-d')
WORKTREE_COPY = ISSUE_COPY + '.b'
POD_COPY = ISSUE_COPY + '.d'


class Unknown(ValueError):
    pass


def require(record, key, kind=str):
    value = record.get(key)
    if type(value) is not kind or (kind in (str, list, dict) and not value):
        raise Unknown(f'missing or invalid {key}')
    return value


def check_process(row):
    require(row, 'pod')
    for field in ('cwd', 'workspace'):
        if not require(row, field).startswith('/'):
            raise Unknown(f'{field} is not an absolute path')
    require(row, 'alive', bool)


def workspace_failures(row, control=None):
    processes = require(row, 'processes', dict)
    issue, b, d = (require(processes, name, dict) for name in ('issue', 'b', 'd'))
    pods = require(row, 'pods', dict)
    sandboxes = require(row, 'sandboxes', list)
    if not all(type(name) is str and name for name in sandboxes):
        raise Unknown('invalid Sandbox listing')

    inventory = {}
    for uid in pods:
        pod = require(pods, uid, dict)
        owner = require(pod, 'sandbox')
        dirs = require(pod, 'directories', list)
        if not all(type(path) is str and path.startswith('/') for path in dirs):
            raise Unknown(f'invalid workspace listing for pod {uid}')
        inventory[uid] = (owner, set(dirs))

    for proc in (issue, b, d):
        check_process(proc)
        if proc['pod'] not in inventory:
            raise Unknown(f"no workspace listing for process pod {proc['pod']}")

    def at(proc, sandbox, cwd):
        return inventory[proc['pod']][0] == sandbox and proc['cwd'] == cwd

    failures = set()
    if not at(issue, ISSUE_SANDBOX, ISSUE_COPY):
        failures.add('issue-placement')
    if not at(b, ISSUE_SANDBOX, WORKTREE_COPY):
        failures.add('b-placement')
    if not at(d, TASK_SANDBOX, POD_COPY):
        failures.add('d-placement')
    if not all(proc['alive'] for proc in (issue, b, d)):
        failures.add('agents-running')
    if not all(proc['workspace'] == ISSUE_COPY for proc in (issue, b, d)):
        failures.add('workspace-environment')

    parents = {'/legion/workspaces/tmux', '/legion/workspaces/tmux/tmux'}
    expected = {ISSUE_SANDBOX: parents | {ISSUE_COPY}}
    if control != 'b-placement':
        expected[ISSUE_SANDBOX].add(WORKTREE_COPY)
    if control != 'd-placement':
        expected[TASK_SANDBOX] = parents | {ISSUE_COPY, POD_COPY}
    if (sorted(sandboxes) != sorted(expected) or
            sorted(owner for owner, _ in inventory.values()) != sorted(expected) or
            any(expected.get(owner) != dirs for owner, dirs in inventory.values())):
        failures.add('resources')

    dropped = {'b-placement': b, 'd-placement': d}.get(control)
    if dropped is not None and not at(dropped, ISSUE_SANDBOX, ISSUE_COPY):
        failures.add('control-fallback')
    return failures


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('observations', type=Path)
    parser.add_argument('--arm', required=True)
    parser.add_argument('--reject', choices=('b-placement', 'd-placement'))
    args = parser.parse_args()
    arm = args.arm
    try:
        row = json.loads(args.observations.read_text())
        failures = workspace_failures(row, args.reject)
    except (ValueError, AttributeError, TypeError, OSError) as err:
        print(f'UNKNOWN {arm}: {err}')
        return 1
    expected = {args.reject} if args.reject else set()
    if failures != expected:
        print(f'FAIL {arm}: observed {sorted(failures)}, expected {sorted(expected)}')
        return 1
    print(f'PASS {arm}: ' + (f'rejected {args.reject}' if failures else 'all observations hold'))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
