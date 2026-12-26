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
ISSUE_POD, TASK_POD = 'pod-uid-issue-0001', 'pod-uid-task-0002'
ISSUE_OWNER, TASK_OWNER = 'sandbox-owner-of-the-issue', 'sandbox-owner-of-task-d'


def process(pod, cwd):
    return {'pod': pod, 'cwd': cwd, 'workspace': ISSUE_COPY, 'alive': True}


def observations(control=None):
    parents = ['/legion/workspaces/tmux', '/legion/workspaces/tmux/tmux']
    data = {
        'processes': {
            'issue': process(ISSUE_POD, ISSUE_COPY),
            'b': process(ISSUE_POD, ISSUE_COPY + '.b'),
            'd': process(TASK_POD, ISSUE_COPY + '.d'),
        },
        'sandboxes': [ISSUE_OWNER, TASK_OWNER],
        'pods': {
            ISSUE_POD: {'sandbox': ISSUE_OWNER, 'directories': parents + [ISSUE_COPY, ISSUE_COPY + '.b']},
            TASK_POD: {'sandbox': TASK_OWNER, 'directories': parents + [ISSUE_COPY, ISSUE_COPY + '.d']},
        },
    }
    if control == 'b-placement':
        data['processes']['b'] = process(ISSUE_POD, ISSUE_COPY)
        data['pods'][ISSUE_POD]['directories'].remove(ISSUE_COPY + '.b')
    if control == 'd-placement':
        data['processes']['d'] = process(ISSUE_POD, ISSUE_COPY)
        data['sandboxes'].remove(TASK_OWNER)
        del data['pods'][TASK_POD]
    return data


class PlacementTest(unittest.TestCase):
    def test_all_three_places_and_no_extra_resources(self):
        self.assertEqual(judge.workspace_failures(observations()), set())

    def test_each_place_requires_its_exact_directory_and_pod(self):
        for role, field, value, diagnostics in (
            ('issue', 'cwd', ISSUE_COPY + '.b', {'issue-placement'}),
            ('issue', 'pod', TASK_POD, {'b-placement', 'd-placement', 'resources'}),
            ('b', 'cwd', ISSUE_COPY + '.other', {'b-placement'}),
            ('b', 'pod', TASK_POD, {'b-placement'}),
            ('d', 'cwd', ISSUE_COPY, {'d-placement'}),
            ('d', 'pod', ISSUE_POD, {'d-placement', 'resources'}),
        ):
            with self.subTest(role=role, field=field):
                data = observations()
                data['processes'][role][field] = value
                self.assertEqual(judge.workspace_failures(data), diagnostics)

    def test_the_task_pod_needs_a_sandbox_of_its_own(self):
        data = observations()
        data['pods'][TASK_POD]['sandbox'] = ISSUE_OWNER
        data['sandboxes'].remove(TASK_OWNER)
        self.assertEqual(judge.workspace_failures(data), {'d-placement', 'resources'})

    def test_workspace_environment_keeps_pointing_to_issue(self):
        data = observations()
        data['processes']['d']['workspace'] = ISSUE_COPY + '.d'
        self.assertEqual(judge.workspace_failures(data), {'workspace-environment'})

    def test_resources_include_no_extra_sandbox_pod_or_workspace(self):
        data = observations()
        data['sandboxes'].append('sandbox-owner-of-nothing')
        self.assertEqual(judge.workspace_failures(data), {'resources'})
        data = observations()
        data['sandboxes'].append('sandbox-owner-of-a-stray-pod')
        data['pods']['pod-uid-stray-0003'] = {'sandbox': 'sandbox-owner-of-a-stray-pod', 'directories': [ISSUE_COPY]}
        self.assertEqual(judge.workspace_failures(data), {'resources'})
        for pod in (ISSUE_POD, TASK_POD):
            with self.subTest(pod=pod):
                data = observations()
                data['pods'][pod]['directories'].append(ISSUE_COPY + '.extra')
                self.assertEqual(judge.workspace_failures(data), {'resources'})
        data = observations()
        data['pods'][TASK_POD]['directories'].remove(ISSUE_COPY)
        self.assertEqual(judge.workspace_failures(data), {'resources'})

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
                data['pods'][ISSUE_POD]['directories'].append(ISSUE_COPY + '.extra')
                self.assertEqual(judge.workspace_failures(data, control), {control, 'resources'})
                data = observations(control)
                data['processes'][{'b-placement': 'b', 'd-placement': 'd'}[control]]['cwd'] = '/legion/workspaces/tmux/tmux'
                self.assertEqual(judge.workspace_failures(data, control), {control, 'control-fallback'})
                self.assertNotEqual(judge.workspace_failures(observations(), control), {control})

    def test_missing_evidence_is_unknown_even_with_a_correct_control_failure(self):
        for missing in ('sandboxes', 'pods', 'directories', 'cwd', 'alive'):
            with self.subTest(missing=missing), self.assertRaises(judge.Unknown):
                data = observations('b-placement')
                if missing == 'directories':
                    data['pods'][ISSUE_POD]['directories'] = []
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
