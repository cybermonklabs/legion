#!/usr/bin/env python3
"""Copy one completed worker's tracked and untracked diff to its clean jj clone."""
import os
import pathlib
import shutil
import subprocess
import sys

source = pathlib.Path(sys.argv[1]).resolve(strict=True)
target = pathlib.Path(sys.argv[2]).resolve(strict=True)

def cmd(cwd, *args):
    return subprocess.check_output(args, cwd=cwd)

if source == target or source in target.parents or target in source.parents:
    raise SystemExit('source and target must be separate workspaces')
base = cmd(source, 'git', 'rev-parse', 'HEAD').strip()
parent = cmd(target, 'jj', 'log', '-r', '@-', '--no-graph', '-T', 'commit_id').strip()
if base != parent:
    raise SystemExit(f'different base: {base!r} != {parent!r}')
status = cmd(target, 'jj', 'status')
if b'The working copy has no changes.' not in status:
    raise SystemExit('target working copy is not clean')
raw = cmd(source, 'git', 'status', '--porcelain=v1', '-z', '--untracked-files=all')
items = [x for x in raw.split(b'\0') if x]
if not items:
    raise SystemExit('source has no changes')
for item in items:
    state, name = item[:2].decode(), os.fsdecode(item[3:])
    if any(x in state for x in 'RCU'):
        raise SystemExit(f'unsupported status {state!r} for {name!r}')
    relative = pathlib.PurePosixPath(name)
    if relative.is_absolute() or '..' in relative.parts:
        raise SystemExit(f'unsafe path {name!r}')
    old, new = source / name, target / name
    if relative.parts[0] in {'.git', '.jj', '.codegraph'}:
        raise SystemExit(f'repository metadata excluded: {name!r}')
    if not new.parent.resolve().is_relative_to(target):
        raise SystemExit(f'target escapes workspace: {name!r}')
    if 'D' in state:
        if not new.is_file() and not new.is_symlink():
            raise SystemExit(f'deleted path missing at target: {name}')
        new.unlink()
        print('deleted', name)
    elif old.is_symlink():
        new.parent.mkdir(parents=True, exist_ok=True)
        if new.is_symlink() or new.exists():
            new.unlink()
        new.symlink_to(os.readlink(old))
        if os.readlink(new) != os.readlink(old):
            raise SystemExit(f'symlink mismatch: {name}')
        print('copied link', name)
    elif old.is_file():
        new.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(old, new)
        if old.read_bytes() != new.read_bytes():
            raise SystemExit(f'copy mismatch: {name}')
        print('copied', name)
    else:
        raise SystemExit(f'unsupported source path: {name}')
print(f'verified {len(items)} changed paths against {base.decode()}')
