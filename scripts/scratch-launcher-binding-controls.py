#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

root = Path.cwd()
module = root / 'packages/daemon'
output = Path('/work/out/launcher-binding')
output.mkdir(parents=True, exist_ok=True)
environment = dict(os.environ, GOMAXPROCS='4', GOMEMLIMIT='5GiB', GOFLAGS='-p=2')
selected = '^TestClaudeKeeper(RetriesBindingUntilBothSavedRowsAreReadable|MissingResumeRemainsGoneAfterReservation)$'
command = ['go', '-C', str(module), 'test', './internal/launcher', '-vet=off', '-count=1', '-v', '-timeout=3m', '-run', selected]
results = []
def run(name, arguments, expected_failures=()):
    path = output / (name + '.log')
    with path.open('w') as log:
        result = subprocess.run(arguments, env=environment, stdout=log, stderr=subprocess.STDOUT)
    text = path.read_text(errors='replace')
    passed = re.findall(r'^\s*--- PASS: ([^\n]+)', text, re.M)
    failed = re.findall(r'^\s*--- FAIL: ([^\n]+)', text, re.M)
    skipped = re.findall(r'^\s*--- SKIP: ([^\n]+)', text, re.M)
    if expected_failures:
        accepted = result.returncode == 1 and all(any(name in failure for failure in failed) for name in expected_failures) and 'panic:' not in text
    else:
        accepted = result.returncode == 0 and len(passed) >= 4 and not failed and not skipped
    row = dict(name=name, command=arguments, exit=result.returncode, passed=passed, failed=failed, skipped=skipped, accepted=accepted)
    results.append(row)
    print(json.dumps(row), flush=True)
    print(text, flush=True)
    (output / 'results.json').write_text(json.dumps(results, indent=2))
    return accepted

if not run('candidate', command):
    sys.exit(1)
overlays = {}
for file, before, after in [
    ('claude_save.go', '\tk.nameTranscript(path)\n\tf.saved = int64(len(row))\n\tk.sources.saved', '\tk.sources.saved'),
    ('claude.go', 'if f == k.transcript && k.resumes && blank(row.Content) {', 'if f == k.transcript && k.resumes && k.fence != nil && blank(row.Content) {'),
]:
    source = module / 'internal/launcher' / file
    text = source.read_text()
    if text.count(before) != 1:
        raise RuntimeError('control source anchor is not unique: ' + file)
    text = text.replace(before, after, 1)
    if file == 'claude_save.go':
        anchor = '\tsourceRow, _, err := k.readRow(ctx, sources)'
        if text.count(anchor) != 1:
            raise RuntimeError('binding control anchor is not unique')
        text = text.replace(anchor, '\tk.nameTranscript(path)\n\tf.saved = int64(len(row))\n' + anchor, 1)
    target = output / file
    target.write_text(text)
    overlays[str(source)] = str(target)
manifest = output / 'overlay.json'
manifest.write_text(json.dumps({'Replace': overlays}))
control = command[:5] + ['-overlay', str(manifest)] + command[5:]
if not run('without-both-repairs', control, ('TestClaudeKeeperRetriesBindingUntilBothSavedRowsAreReadable', 'TestClaudeKeeperMissingResumeRemainsGoneAfterReservation/owned_false')):
    sys.exit(1)
print('Both source controls failed at their behavioral assertions; candidate passed.', flush=True)
