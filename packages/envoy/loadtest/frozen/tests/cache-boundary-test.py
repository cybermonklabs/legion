import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent


def run(arguments, environment, cwd):
    return subprocess.run(arguments, cwd=cwd, env=environment, text=True, capture_output=True, timeout=30)


class CacheBoundaryTest(unittest.TestCase):
    def test_cache_boundaries(self):
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory).resolve()
            repository = work / 'repository'
            source = repository / 'packages/envoy/loadtest/limits-job'
            source.mkdir(parents=True)
            (source / 'make-part.sh').write_text('printf "invoked\\n" > "$CAPTURE"\n')
            (source / 'lib.sh').write_text('BUCKET=example-frozen-bucket\n')
            (source / 'stage.sh').write_text('url=https://storage.googleapis.com/upload/storage/v1/b/example-frozen-bucket/o?uploadType=media\n')
            environment = {key: value for key, value in os.environ.items()
                           if not key.startswith('GIT_') and key not in ('FROZEN_LIMITS_CACHE', 'COPY_BUCKET', 'BASH_ENV', 'ENV')}
            environment.update(GIT_AUTHOR_NAME='fixture', GIT_AUTHOR_EMAIL='fixture@example.test',
                               GIT_COMMITTER_NAME='fixture', GIT_COMMITTER_EMAIL='fixture@example.test',
                               GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                               GIT_CEILING_DIRECTORIES=str(work), COPY_BUCKET='example-frozen-bucket')
            for arguments in (['init', '-q', str(repository)], ['-C', str(repository), 'add', '.'],
                              ['-C', str(repository), 'commit', '-qm', 'fixture']):
                result = run(['git', *arguments], environment, work)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            result = run(['git', '-C', str(repository), 'rev-parse', 'HEAD'], environment, work)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            commit = result.stdout.strip()
            checkout = work / 'checkout'
            frozen = checkout / 'packages/envoy/loadtest/frozen'
            frozen.mkdir(parents=True)
            result = run(['git', 'init', '-q', str(checkout)], environment, work)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            foreign = work / 'foreign-repository'
            shutil.copytree(repository, foreign)
            result = run(['git', '-C', str(foreign), 'config', 'core.worktree', str(foreign)], environment, work)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            capture = work / 'invoked'
            environment['CAPTURE'] = str(capture)
            git_trace = work / 'git-trace.json'

            def invoke(owner, cache, git_environment=None):
                capture.unlink(missing_ok=True)
                git_trace.unlink(missing_ok=True)
                return run(['bash', '-c', '''set -euo pipefail
source "$1"
frozen_limits_scripts_prepare "$2" "$3" "$4" || exit "$?"
bash "$frozen_limits_scripts_dir/packages/envoy/loadtest/limits-job/make-part.sh"
''', 'cache-boundary-test', str(tools / 'runtime/limits-cache.sh'), str(owner), commit,
                            str(repository / '.git')], {**environment, **(git_environment or {}),
                            'FROZEN_LIMITS_CACHE': str(cache), 'GIT_TRACE2_EVENT': str(git_trace)}, work)

            cache = work / 'cache'
            result = invoke(frozen, cache)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(capture.read_text(), 'invoked\n')
            staged = cache / commit
            manifest = (staged / '.source-files.sha256').read_bytes()
            inode = staged.stat().st_ino
            for original in source.iterdir():
                self.assertEqual((staged / 'packages/envoy/loadtest/limits-job' / original.name).read_bytes(), original.read_bytes())
            external_link = work / 'external-cache-link'
            external_link.symlink_to(cache, target_is_directory=True)
            result = invoke(frozen, external_link)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(capture.read_text(), 'invoked\n')
            self.assertEqual(staged.stat().st_ino, inode)
            self.assertEqual((staged / '.source-files.sha256').read_bytes(), manifest)

            def archive_calls():
                events = (json.loads(line) for line in git_trace.read_text().splitlines())
                return [event['argv'][1:] for event in events
                        if event['event'] == 'start' and 'archive' in event['argv']]

            archive_command = [f'--git-dir={repository / ".git"}', 'archive', commit,
                               'packages/envoy/loadtest/limits-job']
            foreign_git_dir = str(foreign / '.git')
            for name, inherited in (
                    ('git-dir', {'GIT_DIR': foreign_git_dir}),
                    ('git-dir-work-tree', {'GIT_DIR': foreign_git_dir, 'GIT_WORK_TREE': str(foreign)}),
                    ('git-common-dir', {'GIT_COMMON_DIR': foreign_git_dir}),
                    ('git-dir-work-tree-common-dir', {'GIT_DIR': foreign_git_dir, 'GIT_WORK_TREE': str(foreign),
                                                     'GIT_COMMON_DIR': foreign_git_dir})):
                with self.subTest(git_environment=name):
                    external_cache = work / ('external-' + name)
                    result = invoke(frozen, external_cache, inherited)
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertEqual(capture.read_text(), 'invoked\n')
                    self.assertEqual(archive_calls(), [archive_command])
                    external_staged = external_cache / commit
                    for original in source.iterdir():
                        self.assertEqual((external_staged / 'packages/envoy/loadtest/limits-job' / original.name).read_bytes(), original.read_bytes())
                    external_manifest = (external_staged / '.source-files.sha256').read_bytes()
                    external_inode = external_staged.stat().st_ino
                    result = invoke(frozen, external_cache, inherited)
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertEqual(capture.read_text(), 'invoked\n')
                    self.assertEqual(archive_calls(), [])
                    self.assertEqual(external_staged.stat().st_ino, external_inode)
                    self.assertEqual((external_staged / '.source-files.sha256').read_bytes(), external_manifest)

                    internal_cache = checkout / ('cache-' + name)
                    result = invoke(frozen, internal_cache, inherited)
                    if result.returncode == 0:
                        self.assertEqual(capture.read_text(), 'invoked\n')
                        self.assertEqual(archive_calls(), [archive_command])
                        self.fail('internal-cache escape: helper staged and invoked pinned synthetic source inside owning checkout')
                    self.assertIn('outside', result.stderr)
                    self.assertFalse(internal_cache.exists(), 'refused cache directory was created')
                    self.assertEqual(archive_calls(), [])
                    self.assertFalse(capture.exists(), 'archived fixture ran before refusal')

            linked_root_target = checkout / 'root-cache'
            linked_root_target.mkdir()
            linked_root = work / 'checkout-cache-link'
            linked_root.symlink_to(linked_root_target, target_is_directory=True)
            cases = [('root link into checkout', frozen, linked_root, 'outside', linked_root_target / commit)]

            entry_target = checkout / 'entry-target'
            shutil.copytree(staged, entry_target)
            entry_cache = work / 'entry-cache'
            entry_cache.mkdir()
            (entry_cache / commit).symlink_to(entry_target, target_is_directory=True)
            cases.append(('commit entry link into checkout', frozen, entry_cache, 'symbolic links', None))

            for name, relative in (('file', 'packages/envoy/loadtest/limits-job/make-part.sh'),
                                   ('directory', 'packages/envoy/loadtest/limits-job'),
                                   ('manifest', '.source-files.sha256')):
                nested_cache = work / (name + '-cache')
                nested = nested_cache / commit
                shutil.copytree(staged, nested)
                target = checkout / (name + '-target')
                path = nested / relative
                if path.is_dir():
                    shutil.copytree(path, target)
                    shutil.rmtree(path)
                else:
                    target.write_bytes(path.read_bytes())
                    path.unlink()
                path.symlink_to(target, target_is_directory=target.is_dir())
                cases.append((name + ' link into checkout', frozen, nested_cache, 'symbolic links', None))

            jj_checkout = work / 'jj-checkout'
            result = run(['jj', 'git', 'init', '--no-colocate', str(jj_checkout)], environment, work)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertFalse((jj_checkout / '.git').exists())
            jj_frozen = jj_checkout / 'packages/envoy/loadtest/frozen'
            jj_frozen.mkdir(parents=True)
            result = run(['git', '-C', str(jj_frozen), 'rev-parse', '--show-toplevel'], environment, work)
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
            jj_cache = jj_checkout / 'cache-outside-frozen'
            cases.append(('jj-only checkout', jj_frozen, jj_cache, 'owning checkout', jj_cache))

            unowned = work / 'unowned/packages/envoy/loadtest/frozen'
            unowned.mkdir(parents=True)
            result = run(['git', '-C', str(unowned), 'rev-parse', '--show-toplevel'], environment, work)
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
            unowned_cache = work / 'unowned-external-cache'
            cases.append(('no Git or jj owning root', unowned, unowned_cache, 'owning checkout', unowned_cache))

            for name, owner, configured_cache, reason, absent in cases:
                with self.subTest(case=name):
                    result = invoke(owner, configured_cache)
                    self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertIn(reason, result.stderr)
                    self.assertFalse(capture.exists(), 'archived fixture ran before refusal')
                    if absent is not None:
                        self.assertFalse(absent.exists(), 'refused cache received staged files')


if __name__ == '__main__':
    unittest.main(argv=[sys.argv[0]], verbosity=2)
