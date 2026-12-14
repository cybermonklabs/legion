#!/usr/bin/env python3
"""Run the named test functions selected from changed Go test bodies."""
import json
import os
import pathlib
import subprocess
import sys

repo, base, output = map(pathlib.Path, sys.argv[1:4])
only = sys.argv[4] if len(sys.argv) > 4 else None
listing = subprocess.check_output(['python3', '/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/changed-go-tests.py', str(repo), str(base)], text=True)
groups = {}
package = None
for line in listing.splitlines():
    if line.startswith('  '):
        if package is None:
            raise SystemExit('UNKNOWN: test without package')
        groups[package].append(line.strip())
    else:
        package = line.split(': ', 1)[0]
        groups[package] = []
if not groups or any(not tests for tests in groups.values()):
    raise SystemExit('UNKNOWN: no test names for at least one package')
if only is not None:
    if only not in groups:
        raise SystemExit(f'UNKNOWN: no changed test functions in {only}')
    groups = {only: groups[only]}
output.mkdir(parents=True, exist_ok=False)
env = os.environ.copy()
env['LEGION_TEST_PG_DSN'] = 'postgres://legion:pw@127.0.0.1:57790/legion?sslmode=disable'
env['GOMAXPROCS'] = '4'
for package, tests in groups.items():
    pattern = '^(' + '|'.join(tests) + ')$'
    cmd = ['go', 'test', '-p', '8', '-parallel', '4', '-count=1', '-race', '-json', './' + package, '-run', pattern]
    result = subprocess.run(cmd, cwd=repo / 'packages/daemon', env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    (output / (package.replace('/', '-') + '.jsonl')).write_text(result.stdout)
    (output / (package.replace('/', '-') + '.stderr')).write_text(result.stderr)
    verdicts = {}
    for line in result.stdout.splitlines():
        try:
            item = json.loads(line)
        except json.JSONDecodeError:
            continue
        if item.get('Test') in tests and item.get('Action') in {'pass', 'fail', 'skip'}:
            verdicts[item['Test']] = item['Action']
    missing = [name for name in tests if verdicts.get(name) != 'pass']
    print(f'{package}: {len(tests) - len(missing)}/{len(tests)} passed; exit {result.returncode}', flush=True)
    if result.returncode or missing:
        print('NOT PASS:', ', '.join(f'{name}={verdicts.get(name, "UNKNOWN")}' for name in missing), flush=True)
        print(result.stderr, flush=True)
        raise SystemExit(1)
