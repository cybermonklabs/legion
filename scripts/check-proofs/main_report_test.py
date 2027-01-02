import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import main_report

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / '.github/scripts'))
import ci_concurrency_test as actions


class MainReportTest(unittest.TestCase):
    def test_missing_part_cannot_report_a_pass(self):
        sha = 'a' * 40
        pack = {'head': sha, 'part': 1, 'parts': 2, 'driver_head': sha, 'map_head': sha,
                'checks': {'proof': {'outcome': 'passed', 'complete': True, 'sha256': 'd' * 64}}}
        result = main_report.combine([pack], sha, sha, ['proof', 'unseen'], 2)
        self.assertEqual(result['missing_parts'], [2])
        self.assertEqual(result['checks']['proof']['outcome'], 'unknown')
        self.assertEqual(result['checks']['unseen']['outcome'], 'unknown')

    def test_aggregate_uses_the_failing_part_and_its_exact_diagnostic(self):
        sha = 'a' * 40
        meta = {'complete': True, 'sha256': 'd' * 64, 'first_failing_line': None, 'reason': None}
        pack = {'head': sha, 'parts': 2, 'driver_head': sha, 'map_head': sha}
        passed = pack | {'part': 1, 'checks': {'proof': meta | {'outcome': 'passed'}}}
        failed = pack | {'part': 2, 'checks': {'proof': meta | {
            'outcome': 'failed', 'reason': 'TARGET_RED', 'first_failing_line': 'TestMain: schema mismatch'}}}
        result = main_report.combine([passed, failed], sha, sha, ['proof'], 2)
        self.assertEqual(result['missing_parts'], [])
        self.assertEqual(result['checks']['proof']['outcome'], 'failed')
        self.assertEqual(result['checks']['proof']['first_failing_line'], 'TestMain: schema mismatch')

    def test_main_push_skips_unpublished_map_lookup(self):
        workflow = actions.load('check-proofs.yaml')
        step = next(step for step in workflow['jobs']['plan']['steps'] if step.get('id') == 'fallback')
        source = 'git() { printf "proof-head\\trefs/heads/proofs\\n"; }\n' + step['run']
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / 'output'
            env = os.environ | {
                'GITHUB_OUTPUT': str(output),
                'CHECK_PROOFS_MAP': 'missing-map',
                'CHECK_PROOFS_MAP_BRANCH': 'proofs',
                'TOOL_TRIAL': 'false',
            }
            output.touch()
            subprocess.run(['bash', '-c', source], cwd=directory, check=True,
                           env=env | {'GITHUB_EVENT_NAME': 'push'})
            self.assertEqual(output.read_text(), '')
            subprocess.run(['bash', '-c', source], cwd=directory, check=True,
                           env=env | {'GITHUB_EVENT_NAME': 'pull_request'})
            self.assertEqual(output.read_text(), 'head=proof-head\n')

    def test_three_main_pushes_keep_explicit_protected_middle_revision(self):
        workflow = actions.load('check-proofs.yaml')
        workflow['jobs'] = {'plan': {}}
        repository = actions.Repository({'check-proofs.yaml': workflow})
        with tempfile.TemporaryDirectory() as directory:
            env = os.environ | {'GIT_AUTHOR_NAME': 'Fixture', 'GIT_AUTHOR_EMAIL': 'fixture@example.org',
                                'GIT_COMMITTER_NAME': 'Fixture', 'GIT_COMMITTER_EMAIL': 'fixture@example.org'}

            def git(*args):
                return subprocess.check_output(['git', *args], cwd=directory, env=env, text=True).strip()

            git('init', '-q')
            commits = []
            for subject in ['first', 'middle', 'third']:
                git('commit', '--allow-empty', '-qm', subject)
                commits.append(git('rev-parse', 'HEAD'))
            first, middle, third = commits
            a = repository.push('refs/heads/main', first)['check-proofs.yaml']
            b = repository.push('refs/heads/main', middle, before=first)['check-proofs.yaml']
            self.assertEqual(repository.state(b), 'pending')
            protected = repository.start('check-proofs.yaml', {'event_name': 'workflow_dispatch',
                                         'ref': 'refs/heads/main', 'sha': third, 'event': {'inputs': {'commit': middle}}})
            c = repository.push('refs/heads/main', third, before=middle)['check-proofs.yaml']
            self.assertEqual(repository.state(a), 'running')
            self.assertEqual(repository.state(b), 'cancelled')
            self.assertEqual(repository.state(protected), 'running')
            self.assertEqual(repository.state(c), 'pending')
            history = git('rev-list', '--first-parent', third).splitlines()
            self.assertEqual(main_report.intervening(history, {first}), (first, [middle]))
            self.assertEqual(main_report.untested([middle], lambda _: False), ([middle], []))


if __name__ == '__main__':
    unittest.main()
