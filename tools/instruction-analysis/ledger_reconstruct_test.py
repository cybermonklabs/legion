import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest


class ReconstructionTest(unittest.TestCase):
    def make_checkout(self, root):
        origin = 'https://example.invalid/source/instructions'

        def git(*args, when=None):
            env = os.environ if when is None else {**os.environ, 'GIT_AUTHOR_DATE': when, 'GIT_COMMITTER_DATE': when}
            return subprocess.check_output(['git', '-C', root, *args], text=True, env=env,
                                           stderr=subprocess.DEVNULL).strip()

        git('init', '-q', '-b', 'main')
        git('remote', 'add', 'origin', origin)
        role = root / 'packages/daemon/internal/prompts/roles/implementer.md'
        role.parent.mkdir(parents=True)
        role.write_text('# Role\n- Use the earlier instructions.\n')
        sub = root / 'sub'
        sub.mkdir()
        (root / 'AGENTS.md').write_text('# Directory\n- Read the earlier root file.\n')
        (sub / 'ARCHITECTURE.md').write_text('# Structure\n- Follow the earlier structure.\n')
        git('add', 'AGENTS.md', 'sub/ARCHITECTURE.md', str(role))
        git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid', '-c', 'commit.gpgsign=false',
            'commit', '-qm', 'add files', when='2000-01-01T00:00:00Z')
        old = git('rev-parse', 'HEAD')
        (root / 'AGENTS.md').write_text('# Directory\n- Read the later root file.\n')
        role.write_text('# Role\n- Use the later instructions.\n')
        git('add', 'AGENTS.md', str(role))
        git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid', '-c', 'commit.gpgsign=false',
            'commit', '-qm', 'change files', when='2000-01-04T00:00:00Z')
        return origin, old

    def test_repo_as_of_start_and_pinned_role_are_hypotheses_not_loaded(self):
        import ledger_reconstruct

        with TemporaryDirectory() as directory:
            root = Path(directory)
            origin, revision = self.make_checkout(root)
            identity = dict(host='fixture-host', session_id='run', raw_file='/observed/journal.jsonl')
            baseline = {**identity, 'cwd': '/seen/repository/sub', 'started_at': '2000-01-03T00:00:00Z'}
            mapping = dict(source_prefix='/seen/repository', origin=origin, checkout=str(root), ref='refs/heads/main')
            pin = dict(**identity, git_commit=revision, origin=origin, role='implementer', source='fixture-release-pin')
            rows = list(ledger_reconstruct.reconstruct([baseline], [mapping], [pin]))
            self.assertTrue(rows)
            self.assertEqual({row['evidence'] for row in rows}, {'reconstructed'})
            self.assertTrue(all('state' not in row for row in rows))
            self.assertEqual({row['git_commit'] for row in rows}, {revision})
            text = {row['text'] for row in rows}
            self.assertIn('- Read the earlier root file.', text)
            self.assertIn('- Follow the earlier structure.', text)
            self.assertIn('- Use the earlier instructions.', text)
            self.assertNotIn('- Use the later instructions.', text)
            self.assertNotIn('- Read the later root file.', text)

    def test_unknown_role_pin_does_not_substitute_current_role_text(self):
        import ledger_reconstruct

        with TemporaryDirectory() as directory:
            root = Path(directory)
            origin, _ = self.make_checkout(root)
            identity = dict(host='fixture-host', session_id='run', raw_file='/observed/journal.jsonl')
            baseline = {**identity, 'cwd': '/unmapped', 'started_at': '2000-01-03T00:00:00Z'}
            mapping = dict(source_prefix='/seen/repository', origin=origin, checkout=str(root), ref='refs/heads/main')
            pin = dict(**identity, git_commit='a' * 40, origin=origin, role='implementer', source='fixture-release-pin')
            self.assertEqual(list(ledger_reconstruct.reconstruct([baseline], [mapping], [pin])), [])


if __name__ == '__main__':
    unittest.main()
