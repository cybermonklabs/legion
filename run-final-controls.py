#!/usr/bin/env python3
import os
import pathlib
import subprocess

base = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/final-controls')
repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-s1-jj/packages/daemon')
env = os.environ.copy()
env['LEGION_TEST_PG_DSN'] = 'postgres://legion:pw@127.0.0.1:57790/legion?sslmode=disable'
env['GOMAXPROCS'] = '4'
for name, marker in [('drop-handoff', 'Handoff: plan version 1'), ('extra-notice', 'wrote 2 notices'), ('delete-standin', "stand-in's plan handoff")]:
    cmd = ['go', 'test', '-p', '8', '-race', '-count=1', '-overlay=' + str(base / (name + '.json')), './internal/workflow', '-run', '^TestNoMoveSendsPhaseFinishedAndOwnerStepStartsTheAcceptance$', '-v']
    result = subprocess.run(cmd, cwd=repo, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    (base / (name + '.log')).write_text(result.stdout)
    if result.returncode == 0 or marker not in result.stdout or '--- FAIL: TestNoMoveSendsPhaseFinishedAndOwnerStepStartsTheAcceptance' not in result.stdout:
        print(f'UNKNOWN {name}: exit {result.returncode}; required failure not seen\n{result.stdout}', flush=True)
        raise SystemExit(1)
    print(f'PASS control {name}: test failed on {marker!r}', flush=True)
