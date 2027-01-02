"""Commit named files of a directory onto a parent commit by rewriting only the trees above them.

usage: commit-paths.py <clone> <files root> <parent commit> <message file> <path list>
"""
import subprocess
import sys
from pathlib import Path

clone, root, parent, message, listing = sys.argv[1:6]
root = Path(root)


def git(*args, data=None):
    return subprocess.run(['git', '-C', clone, *args], input=data, check=True, capture_output=True).stdout


def entries(tree):
    out = {}
    for row in git('ls-tree', '-z', tree).split(b'\0'):
        if row:
            meta, name = row.split(b'\t', 1)
            mode, kind, sha = meta.split()
            out[name] = (mode, kind, sha)
    return out


def rebuild(tree, changes):
    held = entries(tree) if tree else {}
    below = {}
    for parts, blob in changes.items():
        if len(parts) == 1:
            mode = held.get(parts[0], (b'100644',))[0]
            held[parts[0]] = (mode, b'blob', blob)
        else:
            below.setdefault(parts[0], {})[parts[1:]] = blob
    for name, inner in below.items():
        old = held.get(name)
        held[name] = (b'040000', b'tree', rebuild(old[2].decode() if old else None, inner).encode())
    data = b''.join(mode + b' ' + kind + b' ' + sha + b'\t' + name + b'\0' for name, (mode, kind, sha) in held.items())
    return git('mktree', '-z', data=data).decode().strip()


paths = [line for line in Path(listing).read_text().splitlines() if line]
changes = {}
for path in paths:
    blob = git('hash-object', '-w', '--path', path, str(root / path)).strip()
    changes[tuple(part.encode() for part in path.split('/'))] = blob
tree = rebuild(git('rev-parse', parent + '^{tree}').decode().strip(), changes)
commit = git('commit-tree', tree, '-p', parent, '-F', message).decode().strip()
changed = git('diff-tree', '-r', '--name-only', parent, commit).decode().splitlines()
if sorted(changed) != sorted(paths):
    sys.exit(f'{commit} changes {sorted(set(changed) ^ set(paths))} other than the list')
for path in paths:
    if git('cat-file', 'blob', f'{commit}:{path}') != (root / path).read_bytes():
        sys.exit(f'{commit}:{path} is not the file on disk')
print(commit, len(changed), 'files')
