import json
import os
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent
HELPER = Path('/work/worktrees/legion/infra9347-launcher-evidence/packages/daemon/docker/legion-testpg')
MISSING = '/proc/999999999/cwd'


def start_probe(source, env, prefix, *links):
    command = source + '\nkey=$1\nshift\nsh -c "$holders_batch" "$key" "$holders_records" "$@"\n'
    return subprocess.run(['/bin/dash', '-c', command, 'probe', prefix, *links], env=env,
                          text=True, capture_output=True, timeout=10, cwd=ROOT)


source = HELPER.read_text().rsplit('\ncase ${1:-} in', 1)[0]
assert 'holders_records=' in source
with tempfile.TemporaryDirectory(prefix='stat-records-', dir=ROOT) as scratch:
    scratch = Path(scratch)
    with subprocess.Popen(['sleep', '90'], cwd=scratch) as child:
        try:
            path = f'/proc/{child.pid}/cwd'
            assert os.path.samefile(path, scratch)
            info = scratch.stat()
            prefix = f'{info.st_dev}:{info.st_ino}'
            valid = start_probe(source, os.environ, prefix, path, MISSING)
            assert valid.returncode == 0 and valid.stdout.splitlines() == [path, 'scanned 2'], valid
            tool = scratch / 'stat'
            control = [f'{prefix} /proc/self/cwd', f'{prefix} {path}']
            missing = f"stat: cannot statx '{MISSING}': No such file or directory"
            good = [*control, missing]
            for name, rows, status in (
                ('empty-exit-one', control, 1),
                ('duplicate-success', [*good, control[1]], 1),
                ('omitted-record', [good[0], missing], 1),
                ('joined-path', [*control, f"stat: cannot statx '{path} {MISSING}': No such file or directory"], 1),
                ('unlisted-path', [*control, "stat: cannot statx '/proc/1/cwd': Permission denied"], 1),
                ('access-error', [*control, f"stat: cannot statx '{MISSING}': Input/output error"], 1),
                ('matching-control', good, 1),
            ):
                tool.write_text('#!/usr/bin/python3\n' + f'import sys\nprint(*{rows!r}, sep=chr(10))\nsys.exit({status})\n')
                tool.chmod(0o700)
                env = dict(os.environ, PATH=f'{scratch}:{os.environ["PATH"]}')
                links = (path,) if name == 'empty-exit-one' else (path, MISSING)
                result = start_probe(source, env, prefix, *links)
                if name == 'matching-control':
                    assert result.returncode == 0 and result.stdout.splitlines() == [path, 'scanned 2'], result
                    continue
                assert result.returncode == 255 and 'scanned ' not in result.stdout, (name, result)
                print(json.dumps({'case': name, 'packing': 'alone', 'result': 'incomplete batch',
                                  'exit': result.returncode}), flush=True)
            print('real stat control observed both links, with a live holder and the expected ENOENT', flush=True)
        finally:
            child.terminate()
