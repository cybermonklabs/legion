#!/usr/bin/env python3
import os
import pathlib
import subprocess
import tempfile

repo = pathlib.Path(__file__).resolve().parent
base = '8d2eb3826612'
ac = 'packages/daemon/internal/prompts/go/architect-common.md'
acc = 'skills/legion-architect/references/acceptance.md'
new = 'skills/legion-architect/references/x.md'

def git(*args, input=None, env=None):
    return subprocess.run(['git', '-C', str(repo), *args], input=input, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env, check=True).stdout

def control(command, expected, must):
    p = subprocess.run(command, cwd=repo, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    lines = p.stdout.splitlines()
    print('CONTROL', ' '.join(must), 'exit', p.returncode, flush=True)
    for needle in must:
        matching = [line for line in lines if needle in line]
        if not matching:
            raise RuntimeError(f'missing {needle!r}; output: {p.stdout}')
        print('\n'.join(matching), flush=True)
    if p.returncode != expected:
        raise RuntimeError(f'expected exit {expected}, got {p.returncode}: {p.stdout}')

with tempfile.TemporaryDirectory(dir=repo, prefix='.size-control-') as work:
    env = os.environ.copy()
    env['GIT_INDEX_FILE'] = str(pathlib.Path(work) / 'index')
    git('read-tree', base, env=env)
    contents = git('show', f'{base}:{ac}')
    matching = [line for line in contents.splitlines(keepends=True) if line.startswith(b'A `pr-merged` notice is a merge of a pull request of the issue')]
    if len(matching) != 1:
        raise RuntimeError('control passage is not unique')
    moved = matching[0]
    changes = {
        ac: contents.replace(moved, b'A new sentence makes this file grow.\n'),
        acc: git('show', f'{base}:{acc}') + moved,
        new: b'new file\n',
    }
    # Growth must be measured independently of moving the passage away.
    changes[ac] = contents + b'A new sentence makes this file grow.\n'
    # Remove the passage from the original while keeping a net byte increase.
    changes[ac] = changes[ac].replace(moved, b'x' * (len(moved) + 1) + b'\n')
    for path, data in changes.items():
        oid = git('hash-object', '-w', '--stdin', input=data).strip().decode()
        git('update-index', '--add', '--cacheinfo', f'100644,{oid},{path}', env=env)
    tree = git('write-tree', env=env).strip().decode()
    commit = git('commit-tree', tree, '-p', base, input=b'Instrument control\n', env=env).strip().decode()
    common = ['python3', 'size-check.py', '--repo', '.', '--base', base, '--head', commit, '--passages-from', 'passages-8d2eb38.json', '--passages', 'ac-pr-merged-now']
    control(common, 1, ['ac-pr-merged-now: found ' + acc, ac + '\t', new + '\t', 'grown', 'new'])
    damaged = pathlib.Path(work) / 'wrong-dir.py'
    damaged.write_text((repo / 'size-check.py').read_text().replace('"skills/legion-worker"', '"skills/legion-worker-misspelled"'))
    control(['python3', str(damaged), '--repo', '.', '--base', base, '--head', base, '--size-only'], 2, ['UNKNOWN', 'legion-worker-misspelled'])
    control(['python3', 'size-check.py', '--repo', '.', '--base', base, '--head', base, '--passages', 'ac-pr-merged', '--require-found-at-base'], 2, ['UNKNOWN', 'ac-pr-merged absent at base'])
