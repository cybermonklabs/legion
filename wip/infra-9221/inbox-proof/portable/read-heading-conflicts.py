import os
from pathlib import Path
import subprocess

root = Path(os.environ["W19_SOURCE_ROOT"])
work = Path(__file__).resolve().parent
env = dict(os.environ, GIT_INDEX_FILE=str(work / 'inbox-heading.index'))
paths = {
    'packages/dispatch/web/src/components/list/priority.tsx',
    'packages/dispatch/web/src/features/inbox/AskOwnerLink.tsx',
}
lines = subprocess.check_output(['git', 'ls-files', '--unmerged'], cwd=root, env=env, text=True).splitlines()
conflicts = {}
for line in lines:
    meta, path = line.split('\t')
    mode, oid, stage = meta.split()
    assert mode == '100644'
    conflicts.setdefault(path, {})[stage] = oid
assert set(conflicts) == paths, conflicts
for name, stages in conflicts.items():
    assert set(stages) == {'1', '2', '3'}
    result = subprocess.run([
        'git', 'merge-file', '--object-id', '--diff3', '-p', '-L', 'current main', '-L', 'pre-heading', '-L', 'heading',
        stages['2'], stages['1'], stages['3'],
    ], cwd=root, capture_output=True)
    if not 1 <= result.returncode <= 127 or b'<<<<<<< current main' not in result.stdout:
        raise SystemExit(f'{name}: {result.returncode}: {result.stderr.decode()}')
    (work / Path(name).name).write_bytes(result.stdout)
