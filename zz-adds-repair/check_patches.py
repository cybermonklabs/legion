from pathlib import Path
import os
import subprocess
import sys

pack = Path(__file__).resolve().parent
workspace = Path('/legion/scratch/tmp/et/ws/adds')
scratch = Path(sys.argv[1]).resolve()
assert scratch.parent == pack and scratch.name.startswith('patch-check.')
environment = dict(os.environ, GIT_INDEX_FILE=str(scratch / 'index'))


def git(*args):
    subprocess.run(['git', '--no-optional-locks', *args], cwd=workspace, env=environment, check=True)


git('read-tree', (pack / 'seams.txt').read_text().strip())
git('apply', '--cached', '--check', str(pack / 'first-commit.patch'))
git('apply', '--cached', str(pack / 'first-commit.patch'))
print('first-commit.patch applies to et-seams with only the counter test added.', flush=True)
git('read-tree', (pack / 'base.txt').read_text().strip())
git('apply', '--cached', '--check', str(pack / 'repair.patch'))
git('apply', '--cached', str(pack / 'repair.patch'))
print('repair.patch applies to the pinned et-adds production commit.', flush=True)
for control in sorted((pack / 'controls').glob('*.patch')):
    git('apply', '--cached', '--check', str(control))
    print(control.name + ' applies after the repair.', flush=True)
