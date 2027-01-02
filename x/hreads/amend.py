"""amend.py <repo> <tree source> <parent> <edits.py> <message file>: one commit on <parent> whose tree is <tree source> with the edits."""
import os, runpy, subprocess, sys, tempfile
w, source, parent, edits, message = sys.argv[1:]
env = dict(os.environ)
def g(*a, inp=None):
    r = subprocess.run(['git', '-C', w, *a], capture_output=True, text=True, input=inp, env=env)
    if r.returncode: sys.exit(f'git {a[:4]}: {r.stderr[:600]}')
    return r.stdout
fd, idx = tempfile.mkstemp(dir='/tmp'); os.close(fd); os.remove(idx); env['GIT_INDEX_FILE'] = idx
g('read-tree', source)
EDIT = runpy.run_path(edits)['EDIT']
held = {l.split('\t')[1]: l.split() for l in g('ls-files', '-s', '--', *EDIT).split('\n') if l}
lines = []
for path, edit in EDIT.items():
    text = edit(g('cat-file', 'blob', held[path][1]) if path in held else '')
    if text is None: lines.append(f'0 {"0"*40}\t{path}'); continue
    lines.append(f'{held[path][0] if path in held else "100644"} {g("hash-object", "-w", "--stdin", inp=text).strip()} 0\t{path}')
g('update-index', '--index-info', inp='\n'.join(lines) + '\n')
tree = g('write-tree').strip(); os.remove(idx)
print(g('commit-tree', tree, '-p', parent, '-F', '-', inp=open(message).read().strip() + '\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer\n').strip())
