#!/usr/bin/env python3
import pathlib
import subprocess
import tempfile

root = pathlib.Path(__file__).resolve().parent
with tempfile.TemporaryDirectory(prefix='.transfer-control-', dir=root) as work:
    work = pathlib.Path(work)
    src, dst = work / 'source', work / 'target'
    src.mkdir()
    def run(cwd, *args):
        return subprocess.run(args, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=True).stdout
    run(src, 'git', 'init', '-b', 'main')
    run(src, 'git', 'config', 'user.name', 'test')
    run(src, 'git', 'config', 'user.email', 'test@example.invalid')
    (src / 'change').write_text('before\n')
    (src / 'remove').write_text('remove\n')
    run(src, 'git', 'add', 'change', 'remove')
    run(src, 'git', 'commit', '-m', 'base')
    run(work, 'jj', 'git', 'clone', '--colocate', str(src), str(dst))
    (src / 'change').write_text('after\n')
    (src / 'remove').unlink()
    (src / 'new').mkdir()
    (src / 'new' / 'entry').write_text('new\n')
    (dst / 'dirty').write_text('do not overwrite\n')
    refused = subprocess.run(['python3', str(root / 'transfer-changes.py'), str(src), str(dst)], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    if refused.returncode == 0 or 'not clean' not in refused.stdout:
        raise RuntimeError('dirty target was not refused: ' + refused.stdout)
    print('PASS: dirty target refused')
    (dst / 'dirty').unlink()
    output = run(work, 'python3', str(root / 'transfer-changes.py'), str(src), str(dst))
    if (dst / 'change').read_text() != 'after\n' or (dst / 'new' / 'entry').read_text() != 'new\n' or (dst / 'remove').exists():
        raise RuntimeError('copied work differs from source')
    print(output, end='')
    print('PASS: modified, deleted and new files copied')
