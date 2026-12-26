import argparse
import json
from pathlib import Path


ISSUE_COPY = '/legion/workspaces/tmux/tmux/place-1'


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
    planned = require(row, 'expected', dict)
    worktree_copy = require(planned, 'worktree_copy')
    pod_copy = require(planned, 'pod_copy')
    pod_branch = require(planned, 'pod_branch')
    if (worktree_copy == pod_copy or
            any(not path.startswith(ISSUE_COPY + '.') or Path(path).parent != Path(ISSUE_COPY).parent
                for path in (worktree_copy, pod_copy))):
        raise Unknown('expected copies must be distinct siblings of the issue copy')
    processes = require(row, 'processes', dict)
    issue, b, d = (require(processes, name, dict) for name in ('issue', 'b', 'd'))
    pods = require(row, 'pods', dict)
    sandboxes = require(row, 'sandboxes', list)
    if not all(type(name) is str and name for name in sandboxes):
        raise Unknown('invalid Sandbox listing')

    inventory = {}
    issue_pods, task_pods = [], []
    for uid in pods:
        pod = require(pods, uid, dict)
        owner = require(pod, 'sandbox')
        dirs = require(pod, 'directories', list)
        if not all(type(path) is str and path.startswith('/') for path in dirs):
            raise Unknown(f'invalid workspace listing for pod {uid}')
        branch = pod.get('task_branch')
        if type(branch) is not str:
            raise Unknown(f'missing or invalid workspace-init task branch for pod {uid}')
        if not branch:
            issue_pods.append(uid)
        elif branch == pod_branch:
            task_pods.append(uid)
        inventory[uid] = (owner, set(dirs))

    for proc in (issue, b, d):
        check_process(proc)
        if proc['pod'] not in inventory:
            raise Unknown(f"no workspace listing for process pod {proc['pod']}")

    issue_pod = issue['pod'] if issue['pod'] in issue_pods else (issue_pods[0] if len(issue_pods) == 1 else None)
    task_pod = task_pods[0] if len(task_pods) == 1 else None
    if task_pod is not None and issue_pod is not None and inventory[task_pod][0] == inventory[issue_pod][0]:
        task_pod = None

    def at(proc, pod, cwd):
        return proc['pod'] == pod and proc['cwd'] == cwd

    failures = set()
    if not at(issue, issue_pod, ISSUE_COPY):
        failures.add('issue-placement')
    if not at(b, issue_pod, worktree_copy):
        failures.add('b-placement')
    if not at(d, task_pod, pod_copy):
        failures.add('d-placement')
    if not all(proc['alive'] for proc in (issue, b, d)):
        failures.add('agents-running')
    if not all(proc['workspace'] == ISSUE_COPY for proc in (issue, b, d)):
        failures.add('workspace-environment')

    parents = {'/legion/workspaces/tmux', '/legion/workspaces/tmux/tmux'}
    expected = {issue_pod: parents | {ISSUE_COPY}}
    if control != 'b-placement':
        expected[issue_pod].add(worktree_copy)
    if control != 'd-placement':
        expected[task_pod] = parents | {ISSUE_COPY, pod_copy}
    if (inventory.keys() != expected.keys() or
            any(inventory[uid][1] != dirs for uid, dirs in expected.items()) or
            sorted(sandboxes) != sorted(owner for owner, _ in inventory.values())):
        failures.add('resources')

    dropped = {'b-placement': b, 'd-placement': d}.get(control)
    if dropped is not None and not at(dropped, issue_pod, ISSUE_COPY):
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
