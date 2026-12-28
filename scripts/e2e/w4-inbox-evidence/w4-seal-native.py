import os
import pathlib
import re
import subprocess
import sys

workspace = pathlib.Path.cwd()
root = pathlib.Path(sys.argv[1]).absolute()
base = sys.argv[2]
main = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
merge_tree = (root / 'merge.tree').read_text().strip()
index = root / 'resolved.index'
if index.exists():
    raise SystemExit(f'The index already exists: {index}')
env = dict(os.environ, GIT_INDEX_FILE=str(index))

def git(*args, **kwargs):
    return subprocess.check_output(['git', *args], env=env, **kwargs)

def tree_entry(tree, path):
    found = subprocess.run(['git', 'ls-tree', tree, path], check=True, capture_output=True, text=True).stdout
    if not found:
        return None
    item, filename = found.rstrip('\n').split('\t')
    mode, kind, oid = item.split()
    if filename != path or kind != 'blob':
        raise SystemExit(f'Unexpected tree entry {found!r}')
    return mode, oid

inventory = [line.split('\t') for line in (root / 'conflicts.tsv').read_text().splitlines()]
if not inventory:
    raise SystemExit('UNKNOWN: no inventory lines')
git('read-tree', merge_tree)
rows = []
for item in inventory:
    kind, path = item[0], item[-1]
    if kind in ('retired', 'retired-recording'):
        if tree_entry(main, path) is not None:
            raise SystemExit(f'Cannot retire a live recording: {path}')
        git('update-index', '--force-remove', '--', path)
    else:
        entry = tree_entry(merge_tree, path)
        if entry is None:
            raise SystemExit(f'No merged stage for {path}')
        mode, _ = entry
        if kind == 'recording':
            main_entry = tree_entry(main, path)
            if main_entry is None:
                raise SystemExit(f'No public recording for {path}')
            mode, oid = main_entry
        elif kind == 'source':
            source = root / path
            if re.search(rb'(?m)^(<<<<<<< |>>>>>>> |=======$)', source.read_bytes()):
                raise SystemExit(f'Unresolved conflict in {source}')
            oid = git('hash-object', '-w', str(source), text=True).strip()
        else:
            raise SystemExit(f'Unknown conflict kind {kind}')
        git('update-index', '--add', '--cacheinfo', f'{mode},{oid},{path}')
    rows.append(f'{kind}\t{path}')
if git('ls-files', '-u'):
    raise SystemExit('Unmerged index entries remain')
tree = git('write-tree', text=True).strip()
changed = git('diff', '--name-status', '--no-renames', base, tree, text=True)
if not changed.strip():
    raise SystemExit('UNKNOWN: candidate has no changes relative to its base')
(root / 'resolved.tree').write_text(tree + '\n')
(root / 'resolved-paths.tsv').write_text('\n'.join(rows) + '\n')
(root / 'diff-paths.tsv').write_text(changed)
(root / 'source.patch').write_bytes(git('diff', '--binary', '--full-index', '--no-renames', base, tree))
print(f'{base} -> {tree}: {len(rows)} resolutions, {len(changed.splitlines())} changed paths')
