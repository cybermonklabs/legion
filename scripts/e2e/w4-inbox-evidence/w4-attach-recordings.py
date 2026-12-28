import os
import pathlib
import subprocess
import sys
import tarfile

archive, original, parent, target, destination = sys.argv[1:]
output = pathlib.Path(destination).absolute()
output.mkdir(exist_ok=False)
root = 'packages/dispatch/e2e/__recordings__/'
env = dict(os.environ, GIT_INDEX_FILE=str(output / 'recording.index'))

def git(*args, **kwargs):
    return subprocess.check_output(['git', *args], env=env, **kwargs)

with tarfile.open(archive) as tar:
    stages = dict(line.split('\t') for line in tar.extractfile('results/stages.tsv').read().decode().splitlines())
    if stages.get('capture') != '0' or stages.get('replay') != '0':
        raise SystemExit(f'The same build must pass both capture and replay: {stages}')
    patch = tar.extractfile('results/recordings.patch').read()
    if not patch:
        raise SystemExit('UNKNOWN: no changes in the successful recording patch')
    (output / 'recordings.patch').write_bytes(patch)

if git('diff', '--name-only', original, target, '--', root):
    raise SystemExit('The target recording paths diverged from the recorded input')
git('read-tree', target)
git('apply', '--cached', '--whitespace=nowarn', str(output / 'recordings.patch'))
tree = git('write-tree', text=True).strip()
paths = git('diff', '--name-only', '--no-renames', target, tree, text=True).splitlines()
if not paths or any(not p.startswith(root) for p in paths):
    raise SystemExit(f'UNKNOWN: patch touched unexpected paths {paths}')
old = 'fef4b2d41155ab8e90fc4c3564760300a3237f17'
retired = set(git('diff', '--diff-filter=D', '--name-only', old, parent, '--', root, text=True).splitlines())
restored = set(git('diff', '--diff-filter=A', '--name-only', '--no-renames', parent, tree, '--', root, text=True).splitlines())
if revived := retired & restored:
    raise SystemExit(f'Patch restores retired recording paths: {sorted(revived)}')
(output / 'tree.txt').write_text(tree + '\n')
(output / 'recordings.paths').write_text('\n'.join(paths) + '\n')
(output / 'source.patch').write_bytes(git('diff', '--binary', '--full-index', '--no-renames', parent, tree))
print(f'Attached {len(paths)} recorded paths to {target}: {tree}')
