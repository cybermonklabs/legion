#!/usr/bin/env python3
import os
import pathlib
import subprocess
import tempfile

root = pathlib.Path(__file__).resolve().parent
old = '085e2a33'
wakes = 'skills/legion-controller/references/wakes.md'
doc = 'docs/kubernetes.md'

def git(*args, data=None, env=None):
    return subprocess.run(['git', '-C', str(root), *args], input=data, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env, check=True).stdout

def run(argv, code, needles):
    p = subprocess.run(argv, cwd=root, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    print(f'CONTROL {argv[-1]} exit {p.returncode}', flush=True)
    if p.returncode != code:
        raise RuntimeError(f'expected {code}: {p.stdout}')
    for needle in needles:
        rows = [line for line in p.stdout.splitlines() if needle in line]
        if not rows:
            raise RuntimeError(f'missing {needle!r}: {p.stdout}')
        print('\n'.join(rows), flush=True)

with tempfile.TemporaryDirectory(dir=root, prefix='.size-extra-') as work:
    work = pathlib.Path(work)
    script = (root / 'size-check.py').read_text()
    needle = '"   - The provider keeps refusing", 1, None)'
    if script.count(needle) != 1:
        raise RuntimeError('count mutation does not match once')
    changed = work / 'wrong-count.py'
    changed.write_text(script.replace(needle, '"   - The provider keeps refusing", 2, None)'))
    run(['python3', str(changed), '--repo', '.', '--base', old, '--head', old, '--size-only'], 2, ['historical total:', 'UNKNOWN: historical passage total differs from 9350'])
    env = os.environ.copy()
    env['GIT_INDEX_FILE'] = str(work / 'index')
    git('read-tree', old, env=env)
    contents = git('show', f'{old}:{wakes}')
    lines = contents.splitlines(keepends=True)
    indices = [i for i, line in enumerate(lines) if line.startswith(b'## `awaiting-person`')]
    if len(indices) != 1:
        raise RuntimeError('historical section is not unique')
    i = indices[0]
    moved = b''.join(lines[i:i+4])
    reduced = b''.join(lines[:i] + lines[i+4:])
    original_doc = git('show', f'{old}:{doc}')
    def commit(files, message):
        for name, data in files.items():
            oid = git('hash-object', '-w', '--stdin', data=data).strip().decode()
            git('update-index', '--add', '--cacheinfo', f'100644,{oid},{name}', env=env)
        tree = git('write-tree', env=env).strip().decode()
        return git('commit-tree', tree, '-p', old, data=(message+'\n').encode(), env=env).strip().decode()
    head = commit({wakes: reduced, doc: original_doc + b'\n' + moved}, 'Move passage')
    run(['python3', 'size-check.py', '--repo', '.', '--base', old, '--head', head, '--passages', 'wakes-awaiting'], 0, ['wakes-awaiting: absent'])
    deleted = commit({doc: original_doc}, 'Delete passage')
    run(['python3', 'size-check.py', '--repo', '.', '--base', old, '--head', deleted, '--passages', 'wakes-awaiting'], 0, ['wakes-awaiting: absent'])
    git('read-tree', old, env=env)
    escalation = 'skills/legion-controller/references/escalation.md'
    contents = git('show', f'{old}:{escalation}')
    matches = [line for line in contents.splitlines(keepends=True) if line.startswith(b'   - The provider keeps refusing')]
    if len(matches) != 1:
        raise RuntimeError('historical provider passage is not unique')
    head = commit({escalation: contents.replace(matches[0], b''), doc: original_doc + b'\n' + matches[0]}, 'Move provider passage')
    run(['python3', 'size-check.py', '--repo', '.', '--base', old, '--head', head, '--passages', 'esc-17'], 0, ['esc-17: absent'])
