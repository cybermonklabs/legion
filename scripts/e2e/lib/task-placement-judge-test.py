import importlib.util
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

JUDGE = Path(__file__).with_name('task-placement-judge.py')
spec = importlib.util.spec_from_file_location('judge', JUDGE)
judge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(judge)

ISSUE_COPY = '/legion/workspaces/tmux/tmux/place-1'
ISSUE_SANDBOX = 'sandbox-owner-of-the-issue'
TASK_SANDBOX = 'sandbox-owner-of-task-d'
WORKTREE_COPY = ISSUE_COPY + '.place-1-task-b-0123456789ab'
POD_COPY = ISSUE_COPY + '.place-1-task-d-abcdef012345'
POD_BRANCH = 'legion/PLACE-1.place-1-task-d-abcdef012345'


def process(pod, cwd):
    return {'pod': pod, 'cwd': cwd, 'workspace': ISSUE_COPY, 'alive': True}


def observations(control=None):
    parents = ['/legion/workspaces/tmux', '/legion/workspaces/tmux/tmux']
    data = {
        'expected': {'worktree_copy': WORKTREE_COPY, 'pod_copy': POD_COPY, 'pod_branch': POD_BRANCH},
        'processes': {
            'issue': process('issue-uid', ISSUE_COPY),
            'b': process('issue-uid', WORKTREE_COPY),
            'd': process('task-uid', POD_COPY),
        },
        'sandboxes': [ISSUE_SANDBOX, TASK_SANDBOX],
        'pods': {
            'issue-uid': {'sandbox': ISSUE_SANDBOX, 'directories': parents + [ISSUE_COPY, WORKTREE_COPY], 'task_branch': ''},
            'task-uid': {'sandbox': TASK_SANDBOX, 'directories': parents + [ISSUE_COPY, POD_COPY], 'task_branch': POD_BRANCH},
        },
    }
    if control == 'b-placement':
        data['processes']['b'] = process('issue-uid', ISSUE_COPY)
        data['pods']['issue-uid']['directories'].remove(WORKTREE_COPY)
    if control == 'd-placement':
        data['processes']['d'] = process('issue-uid', ISSUE_COPY)
        data['sandboxes'].remove(TASK_SANDBOX)
        del data['pods']['task-uid']
    return data


class PlacementTest(unittest.TestCase):
    def test_all_three_places_and_no_extra_resources(self):
        self.assertEqual(judge.workspace_failures(observations()), set())

    def test_each_place_requires_its_exact_directory_and_pod(self):
        for role, field, value, diagnostic in (
            ('issue', 'cwd', WORKTREE_COPY, 'issue-placement'),
            ('issue', 'pod', 'task-uid', 'issue-placement'),
            ('b', 'cwd', ISSUE_COPY + '.other', 'b-placement'),
            ('b', 'pod', 'task-uid', 'b-placement'),
            ('d', 'cwd', ISSUE_COPY, 'd-placement'),
            ('d', 'pod', 'issue-uid', 'd-placement'),
        ):
            with self.subTest(role=role, field=field):
                data = observations()
                data['processes'][role][field] = value
                self.assertEqual(judge.workspace_failures(data), {diagnostic})

    def test_workspace_environment_keeps_pointing_to_issue(self):
        data = observations()
        data['processes']['d']['workspace'] = POD_COPY
        self.assertEqual(judge.workspace_failures(data), {'workspace-environment'})

    def test_resources_include_no_extra_sandbox_or_workspace(self):
        data = observations()
        data['sandboxes'].append('unexpected-sandbox')
        self.assertEqual(judge.workspace_failures(data), {'resources'})
        data = observations()
        stray_owner = 'sandbox-owner-of-a-stray-pod'
        data['sandboxes'].append(stray_owner)
        data['pods']['stray-uid'] = {'sandbox': stray_owner, 'directories': [ISSUE_COPY], 'task_branch': ''}
        self.assertEqual(judge.workspace_failures(data), {'resources'})
        for pod in ('issue-uid', 'task-uid'):
            with self.subTest(pod=pod):
                data = observations()
                data['pods'][pod]['directories'].append(ISSUE_COPY + '.extra')
                self.assertEqual(judge.workspace_failures(data), {'resources'})
        data = observations()
        data['pods']['task-uid']['directories'].remove(ISSUE_COPY)
        self.assertEqual(judge.workspace_failures(data), {'resources'})

    def test_task_pod_requires_its_own_sandbox(self):
        data = observations()
        data['pods']['task-uid']['sandbox'] = ISSUE_SANDBOX
        data['sandboxes'].remove(TASK_SANDBOX)
        self.assertEqual(judge.workspace_failures(data), {'d-placement', 'resources'})

    def test_pod_init_must_name_the_binding_branch(self):
        data = observations()
        data['pods']['task-uid']['task_branch'] = 'legion/PLACE-1.some-other-task'
        self.assertEqual(judge.workspace_failures(data), {'d-placement', 'resources'})

    def test_ignoring_a_place_rejects_just_its_check(self):
        for control in ('b-placement', 'd-placement'):
            with self.subTest(control=control):
                data = observations(control)
                self.assertEqual(judge.workspace_failures(data, control), {control})
                self.assertIn(control, judge.workspace_failures(data))

    def test_control_rejects_any_second_failure_or_no_failure(self):
        for control in ('b-placement', 'd-placement'):
            with self.subTest(control=control):
                data = observations(control)
                data['processes']['issue']['alive'] = False
                self.assertEqual(judge.workspace_failures(data, control), {control, 'agents-running'})
                data = observations(control)
                data['pods']['issue-uid']['directories'].append(ISSUE_COPY + '.extra')
                self.assertEqual(judge.workspace_failures(data, control), {control, 'resources'})
                data = observations(control)
                data['processes'][{'b-placement': 'b', 'd-placement': 'd'}[control]]['cwd'] = '/legion/workspaces/tmux/tmux'
                self.assertEqual(judge.workspace_failures(data, control), {control, 'control-fallback'})
                self.assertNotEqual(judge.workspace_failures(observations(), control), {control})

    def test_missing_evidence_is_unknown_even_with_a_correct_control_failure(self):
        for missing in ('expected', 'sandboxes', 'pods', 'directories', 'task_branch', 'cwd', 'alive'):
            with self.subTest(missing=missing), self.assertRaises(judge.Unknown):
                data = observations('b-placement')
                if missing == 'directories':
                    data['pods']['issue-uid']['directories'] = []
                elif missing == 'task_branch':
                    del data['pods']['task-uid']['task_branch']
                elif missing in ('cwd', 'alive'):
                    del data['processes']['d'][missing]
                else:
                    del data[missing]
                judge.workspace_failures(data, 'b-placement')

    def test_cli_verdict_and_exit_status(self):
        for arm, control in (('drop-worktree', 'b-placement'), ('drop-pod', 'd-placement'), ('placed', None)):
            accepted = observations(control)
            collateral = observations(control)
            collateral['sandboxes'].append('sandbox-owner-of-nothing')
            missing = observations(control)
            del missing['processes']['issue']
            reject = ['--reject', control] if control else []
            for data, status, verdict in ((accepted, 0, 'PASS'), (collateral, 1, 'FAIL'), (missing, 1, 'UNKNOWN')):
                with self.subTest(control=control, verdict=verdict), tempfile.TemporaryDirectory() as temp:
                    path = Path(temp) / 'observations.json'
                    path.write_text(json.dumps(data))
                    result = subprocess.run([sys.executable, '-B', str(JUDGE), str(path), '--arm', arm, *reject],
                                            capture_output=True, text=True, check=False)
                    self.assertEqual(result.returncode, status, result.stdout + result.stderr)
                    self.assertTrue(result.stdout.startswith(f'{verdict} {arm}: '), result.stdout)


if __name__ == '__main__':
    unittest.main()
