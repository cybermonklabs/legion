import argparse
import json
from pathlib import Path


ISSUE_COPY = '/legion/workspaces/tmux/tmux/place-1'
WORKTREE_COPY = ISSUE_COPY + '.b'
POD_COPY = ISSUE_COPY + '.d'
PARENTS = {'/legion/workspaces/tmux', '/legion/workspaces/tmux/tmux'}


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

    # The issue's agent names the issue pod. Every place is judged by pod and Sandbox owner against it:
    # a Sandbox name computed here would be a copy of the runtime's naming, not an observation.
    # A pod has one owner, so D under another owner is also in another pod.
    issue_pod = issue['pod']
    issue_owner = inventory[issue_pod][0]
    failures = set()
    if issue['cwd'] != ISSUE_COPY:
        failures.add('issue-placement')
    if b['pod'] != issue_pod or b['cwd'] != WORKTREE_COPY:
        failures.add('b-placement')
    if inventory[d['pod']][0] == issue_owner or d['cwd'] != POD_COPY:
        failures.add('d-placement')
    if not all(proc['alive'] for proc in (issue, b, d)):
        failures.add('agents-running')
    if not all(proc['workspace'] == ISSUE_COPY for proc in (issue, b, d)):
        failures.add('workspace-environment')

    expected = {issue_pod: PARENTS | {ISSUE_COPY}}
    if control != 'b-placement':
        expected[issue_pod].add(WORKTREE_COPY)
    if control != 'd-placement' and d['pod'] != issue_pod:
        expected[d['pod']] = PARENTS | {ISSUE_COPY, POD_COPY}
    if (inventory.keys() != expected.keys() or
            any(inventory[uid][1] != dirs for uid, dirs in expected.items()) or
            sorted(sandboxes) != sorted(owner for owner, _ in inventory.values())):
        failures.add('resources')

    dropped = {'b-placement': b, 'd-placement': d}.get(control)
    if dropped is not None and (dropped['pod'] != issue_pod or dropped['cwd'] != ISSUE_COPY):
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
