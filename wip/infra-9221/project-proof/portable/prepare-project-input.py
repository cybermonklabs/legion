import io
import json
import os
from pathlib import Path
import subprocess
import tarfile

root = Path(os.environ["W19_SOURCE_ROOT"])
work = Path(__file__).resolve().parent
old = Path(os.environ["W19_ORIGINAL_INPUT"])
base = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
revision = (work / 'project-current.commit').read_text().strip()

def git(*args, input=None, env=None):
    return subprocess.check_output(['git', *args], cwd=root, input=input, env=env)

with tarfile.open(old) as previous:
    old_check = previous.extractfile('check.sh').read().decode()
    lines = previous.extractfile('eager.info').read().split(b'\0')
    entries = [line for line in lines if line.endswith(b'\tpackages/dispatch/web/src/features/project/ProjectPage.tsx')]
    assert len(entries) == 1
    entry = entries[0]
    fault_blob = entry.split(b' ')[1].split(b'\t')[0].decode()
    fault = previous.extractfile(f'blobs/{fault_blob}').read()
    assert git('hash-object', '-w', '--stdin', input=fault).decode().strip() == fault_blob

entries = git('diff-tree', '-r', '--no-commit-id', '--name-only', '-z', base, revision).split(b'\0')
paths = [path.decode() for path in entries if path]
assert set(paths) == {'packages/dispatch/e2e/architecture.e2e.ts', 'packages/dispatch/e2e/traffic.ts'}
candidate = git('ls-tree', '-z', revision, '--', *paths).replace(b' blob ', b' ')
assert candidate.count(b'\0') == 2
candidate_tree = git('rev-parse', f'{revision}^{{tree}}').decode().strip()
index = work / 'project-eager.index'
env = dict(os.environ, GIT_INDEX_FILE=str(index))
git('read-tree', revision, env=env)
git('update-index', '-z', '--index-info', input=entry + b'\0', env=env)
eager_tree = git('write-tree', env=env).decode().strip()
assert eager_tree != candidate_tree

matrix = (work / 'check.sh').read_text()
start = matrix.index('cases=')
end = matrix.index('\nactivate eager\n', start)
assert start < end
recipe = matrix[start:end].replace('$out/$mode', '$out/matrix-$mode')
old_check = old_check.replace('activate eager\n', recipe + '\n\nactivate eager\n', 1)
old_check = old_check.replace('if ((neg)); then rc=1;fi', 'if ((neg)); then rc=1;fi\nrun_matrix eager')
old_check = old_check.replace('browser project --project=chromium', 'run_matrix candidate\nbrowser project --project=chromium')
identity = {'eager': {'tree': eager_tree}, 'candidate': {'ref': revision, 'tree': candidate_tree}}

def add(archive, path, data):
    header = tarfile.TarInfo(path)
    header.size = len(data)
    archive.addfile(header, io.BytesIO(data))

with tarfile.open(work / 'project-current.tar', 'w') as archive:
    add(archive, 'base', (base + '\n').encode())
    add(archive, 'candidate.tree', (candidate_tree + '\n').encode())
    add(archive, 'eager.tree', (eager_tree + '\n').encode())
    add(archive, 'candidate.info', candidate)
    add(archive, 'eager.info', candidate + entry + b'\0')
    add(archive, 'identity', json.dumps(identity, indent=2).encode())
    add(archive, 'check.sh', old_check.encode())
    add(archive, f'blobs/{fault_blob}', fault)
    for row in candidate.split(b'\0'):
        if row:
            oid = row.split(b' ')[1].split(b'\t')[0].decode()
            add(archive, f'blobs/{oid}', git('cat-file', 'blob', oid))
print(json.dumps(identity))
