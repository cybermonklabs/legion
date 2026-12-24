import copy
import importlib.util
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location('judge', Path(__file__).with_name('own-worktree-judge.py'))
judge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(judge)
Unknown = judge.Unknown
git_commands = judge.git_commands
workspace_failures = judge.workspace_failures
mismatch_failures = judge.mismatch_failures
drift_failures = judge.drift_failures


def trace(*commands):
    events = []
    for i, argv in enumerate(commands):
        sid = f'git-session-{i}'
        events.extend(({'event': 'start', 'sid': sid, 'argv': argv},
                       {'event': 'exit', 'sid': sid, 'code': 0}))
    return '\n'.join(map(json.dumps, events)) + '\n'


def process(pod='uid-original', cwd='/legion/workspaces/example/app/work-1'):
    return {'pod': pod, 'cwd': cwd, 'head': 'a' * 40, 'branch': 'refs/heads/legion/WORK-1',
            'file': 'unpublished fixture change', 'alive': True}


def workspace():
    return {'before': process(), 'after': process(), 'tester': process(), 'reviewer': process(),
            'background': {'before': process(), 'after': process(), 'tester': process(),
                           'ticks_before': 7, 'ticks_joined': 10, 'ticks_after': 12},
            'ticks_before': 1, 'ticks_joined': 4, 'ticks_after': 6,
            'b': process(cwd='/legion/workspaces/example/app/work-1..session-copy'),
            'd': process(pod='uid-isolated'),
            'attaches': [
                {'wire': [{'type': 'launcher_start', 'id': f'start-{i}', 'generation': i},
                          {'type': 'launcher_start_result', 'id': f'start-{i}', 'ok': True}],
                 'git': trace(['git', '--git-dir=/legion/repos/app/.git', 'fetch', 'origin', 'main'])}
                for i in (1, 2, 3)],
            'provision': ['workspace-init', 'provision', '--checkout-ref', 'main', '--request-id', 'request-d'],
            'provision_request': 'request-d', 'provision_exit': 0}


class TraceTest(unittest.TestCase):
    def test_extract_global_options_and_subcommand(self):
        self.assertEqual(git_commands(trace(['/usr/bin/git', '-c', 'core.bare=false', '-C', '/work', 'status', '--porcelain'],
                                            ['git', '--git-dir=/legion/clone/.git', 'rev-parse', 'HEAD'])),
                         ['status', 'rev-parse'])

    def test_ignores_args_that_only_name_a_forbidden_command(self):
        self.assertEqual(git_commands(trace(['git', 'fetch', 'origin', 'refs/heads/status'])), ['fetch'])

    def test_process_trace2_records_read_and_mutating_commands(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp, 'trace.jsonl')
            env = dict(os.environ, GIT_TRACE2_EVENT=str(path))
            for args in (['init', '-q'], ['symbolic-ref', 'HEAD'],
                         ['symbolic-ref', 'HEAD', 'refs/heads/other'], ['status', '--porcelain']):
                subprocess.run(['git', '-C', tmp, *args], env=env, capture_output=True, check=True)
            self.assertEqual(git_commands(path.read_text()), ['init', 'branch-update', 'status'])

    def test_missing_or_partial_trace_is_unknown(self):
        for bad in ('', '{', '{"event":"start","sid":"one","argv":["git","fetch"]}\n',
                    '{"event":"exit","sid":"one","code":0}\n'):
            with self.subTest(bad=bad), self.assertRaises(Unknown):
                git_commands(bad)


class WorkspaceTest(unittest.TestCase):
    def test_positive(self):
        self.assertEqual(workspace_failures(workspace()), set())

    def test_every_planted_control_has_one_diagnostic(self):
        for field, key, value, code in (
            ('tester', 'cwd', '/wrong-copy', 'shared-copy'),
            ('reviewer', 'cwd', '/wrong-copy', 'shared-copy'),
            ('after', 'alive', False, 'overlap'),
            ('after', 'file', 'pristine', 'preserved'),
            ('after', 'branch', 'refs/heads/wrong', 'preserved'),
            ('b', 'cwd', process()['cwd'], 'b-placement'),
            ('d', 'pod', process()['pod'], 'd-placement'),
            ('attaches', 0, {'wire': workspace()['attaches'][0]['wire'],
                             'git': trace(['git', 'checkout', '--', 'clean-file'], ['git', 'fetch', 'origin', 'main'])}, 'forbidden-trace'),
            ('attaches', 1, {'wire': workspace()['attaches'][1]['wire'],
                             'git': trace(['git', 'status', '--porcelain'], ['git', 'fetch', 'origin', 'main'])}, 'forbidden-trace'),
            ('attaches', 2, {'wire': [*workspace()['attaches'][2]['wire'], {'type': 'workspace-work'}],
                             'git': workspace()['attaches'][2]['git']}, 'forbidden-trace'),
        ):
            with self.subTest(field=field, key=key, code=code):
                data = workspace()
                data[field][key] = value
                self.assertEqual(workspace_failures(data), {code})

    def test_missing_evidence_cannot_pass_even_in_control(self):
        for field in ('b', 'd', 'background', 'provision', 'attaches'):
            with self.subTest(field=field), self.assertRaises(Unknown):
                data = workspace()
                del data[field]
                workspace_failures(data)
        data = workspace()
        data['attaches'][0]['wire'] = []
        with self.assertRaises(Unknown):
            workspace_failures(data)


class CheckoutTest(unittest.TestCase):
    def test_mismatch_must_reach_exact_architect(self):
        row = {'before_pod': 'uid-1', 'after_pod': 'uid-1', 'git_object': 'b' * 40,
               'requested_commit': 'b' * 40, 'containing_refs': ['refs/heads/unrelated'],
               'requested_ref': 'refs/heads/main', 'ancestor_exit': 1,
               'worker_started': False, 'request': 'request-1', 'attempt': 'attempt-1',
               'architect_subject': 'notifications.dispatch.issue.WORK.WORK-1.session.fact_recorded',
               'events': [{'subject': 'notifications.dispatch.issue.WORK.WORK-1.session.fact_recorded',
                           'request': 'request-1', 'attempt': 'attempt-1', 'state': 'failed',
                           'cause': 'checkout_mismatch'}]}
        self.assertEqual(mismatch_failures(row), set())
        for field, value in [('cause', 'process_exit'), ('attempt', 'attempt-2'), ('request', 'request-2'),
                             ('subject', 'notifications.dispatch.engine.WORK.WORK-1.session.fact_recorded')]:
            with self.subTest(field=field):
                changed = copy.deepcopy(row)
                changed['events'][0][field] = value
                self.assertEqual(mismatch_failures(changed), {'checkout-fact'})
        for field, value in [('after_pod', 'uid-2'), ('ancestor_exit', 0), ('worker_started', True),
                             ('containing_refs', ['refs/heads/unrelated', 'refs/heads/main'])]:
            with self.subTest(field=field):
                self.assertEqual(mismatch_failures(row | {field: value}), {'checkout-refusal'})
        with self.assertRaises(Unknown):
            mismatch_failures(row | {'events': []})

    def test_drift_requires_replacement_and_observed_origin(self):
        row = {'old_pod': 'uid-1', 'new_pod': 'uid-2', 'old_live': True, 'old_gone': True,
               'old_origin': 'https://fixture/owner/other.git', 'old_repo': 'owner/other',
               'new_origin': 'https://fixture/owner/right.git', 'requested_repo': 'owner/right',
               'worker_pod': 'uid-2', 'provision_exit': 0}
        self.assertEqual(drift_failures(row), set())
        self.assertEqual(drift_failures(row | {'new_pod': 'uid-1', 'worker_pod': 'uid-1'}), {'repository-drift'})
        self.assertEqual(drift_failures(row | {'new_origin': row['old_origin']}), {'repository-drift'})
        with self.assertRaises(Unknown):
            drift_failures(row | {'new_origin': ''})


if __name__ == '__main__':
    unittest.main()
