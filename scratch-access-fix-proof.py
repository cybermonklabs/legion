#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

root = Path.cwd()
module = root / 'packages/envoy'
out = Path(tempfile.mkdtemp(prefix='access-error-controls-', dir=os.environ['RUNNER_TEMP']))
source = module / 'internal/bus/privacy_answer.go'
text = source.read_text()
controls = {
    'get-line': '\teventline.APIError("readPrivacyAnswerOnce", "STREAM.MSG.GET", err)\n',
    'list-line': '\teventline.APIError("wholeListRequests.RequestWithContext", "STREAM.INFO", err)\n',
}
env = dict(os.environ, GOMAXPROCS='4', GOMEMLIMIT='5GiB', GOFLAGS='-p=2')
name = 'TestAReadOfThePrivacyAnswerWritesOneLineForEachErrorAnswer'
for control, line in controls.items():
    assert text.count(line) == 1
    mutant = out / (control + '.go')
    mutant.write_text(text.replace(line, '', 1))
    manifest = out / (control + '.json')
    manifest.write_text(json.dumps({'Replace': {str(source): str(mutant)}}))
    command = ['go', 'test', '-tags', 'testhooks', '-vet=off', '-count=1', '-v', '-timeout=3m', '-overlay', str(manifest), '-run', '^' + name + '$', './internal/bus']
    run = subprocess.run(command, cwd=module, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (control + '.log')).write_text(run.stdout)
    print(run.stdout, flush=True)
    assert run.returncode == 1 and '--- FAIL: ' + name in run.stdout and 'the read wrote the API error lines' in run.stdout, (control, run.returncode)
    assert '--- SKIP:' not in run.stdout and 'panic:' not in run.stdout and 'no tests to run' not in run.stdout
    print(json.dumps({'control': control, 'expected_behavior_failure': True}), flush=True)
subprocess.run(['go', 'test', '-tags', 'testhooks', '-vet=off', '-count=1', '-v', '-timeout=3m', '-run', '^' + name + '$', './internal/bus'], cwd=module, env=env, check=True)
print('PRIVACY_ERROR_LINES_RED_GREEN_OBSERVED', flush=True)
