"""land.py <worktree> <old base> <new base> <message>: the worktree's files named in $OWN_PATHS, with their changes since
<old base>, merged file by file into one commit on <new base>."""
import os, subprocess, sys, tempfile
w, old, first, message = sys.argv[1:]
env = dict(os.environ)
def g(*a, inp=None, ok=(0,), text=True):
    r = subprocess.run(['git', '-C', w, *a], capture_output=True, text=text, input=inp, env=env)
    if r.returncode not in ok: sys.exit(f'git {a[:4]}: {r.stderr[:600]}')
    return r.stdout
changed = [l for l in open(os.environ['OWN_PATHS']).read().split('\n') if l]
fd, idx = tempfile.mkstemp(dir=os.environ['TMPDIR']); os.close(fd); os.remove(idx); env['GIT_INDEX_FILE'] = idx
def at(rev, path):
    return g('show', f'{rev}:{path}') if g('ls-tree', rev, '--', path) else None
def put(path, text):
    if text is None: g('update-index', '--force-remove', path); return
    g('update-index', '--add', '--cacheinfo', f'100644,{g("hash-object", "-w", "--stdin", inp=text).strip()},{path}')
def commit(parent):
    tree = g('write-tree').strip()
    return g('commit-tree', tree, '-p', parent, '-F', '-', inp=open(message).read().strip() + '\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer\n').strip()
g('read-tree', first)
for path in changed:
    mine = open(os.path.join(w, path)).read() if os.path.exists(os.path.join(w, path)) else None
    base, theirs = at(old, path), at(first, path)
    if mine == base: print('unchanged', path); continue
    if base == theirs: put(path, mine); continue
    if mine is None or theirs is None: sys.exit(f'{path}: gone on one side')
    d = tempfile.mkdtemp(dir=os.environ['TMPDIR']); names = []
    for name, text in (('mine', mine), ('base', base or ''), ('theirs', theirs)):
        names.append(os.path.join(d, name)); open(names[-1], 'w').write(text)
    r = subprocess.run(['git', 'merge-file', '-p', *names], capture_output=True, text=True)
    print('merged', path, r.returncode)
    if r.returncode: open(os.path.join(d, 'out'), 'w').write(r.stdout); print('  conflict in', d); continue
    put(path, r.stdout)
second = commit(first); print('own', second); print(g('diff', '--stat=150', '--no-renames', first, second)); os.remove(idx)
