import hashlib
import os
import pathlib
import subprocess
import sys

parent, tree, file, directory = sys.argv[1:]
path = 'packages/dispatch/web/src/features/inbox/Inbox.test.tsx'
out = pathlib.Path(directory).absolute()
out.mkdir()
env = dict(os.environ, GIT_INDEX_FILE=str(out / 'private.index'))

def git(*args):
    return subprocess.check_output(['git', *args], env=env)

source = pathlib.Path(file).read_bytes()
if b'<<<<<<< ' in source or b'>>>>>>> ' in source:
    raise SystemExit('Unresolved source conflict')
mode, kind, _, registered = git('ls-tree', tree, path).decode().split()
if kind != 'blob' or registered != path:
    raise SystemExit(f'Expected a tracked blob for {path}')
oid = git('hash-object', '-w', file).decode().strip()
git('read-tree', tree)
git('update-index', '--cacheinfo', f'{mode},{oid},{path}')
sealed = git('write-tree').decode().strip()
changed = git('diff', '--name-only', '--no-renames', tree, sealed).decode().splitlines()
if changed != [path]:
    raise SystemExit(f'Unexpected source paths {changed}')
(out / 'tree.txt').write_text(sealed + '\n')
patch = git('diff', '--binary', '--full-index', '--no-renames', parent, sealed)
(out / 'source.patch').write_bytes(patch)
print(sealed, len(patch), hashlib.sha256(patch).hexdigest())
