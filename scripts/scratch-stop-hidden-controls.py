#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import subprocess
import sys

root = Path.cwd()
module = root / 'packages/daemon'
out = Path('/work/out/stop-hidden-controls')
out.mkdir(parents=True, exist_ok=True)
mode = 'os.Getenv("STOP_HIDDEN_CONTROL")'
changes = {
    'workflow/linger.go': [
        ('"fmt"\n', '"fmt"\n\t"os"\n'),
        ('if !fact.SourceHidden() {\n\t\tclaimed, err := e.claimStop(ctx, tx, fact, fact.Issue)',
         'if !fact.SourceHidden() || ' + mode + ' == "shared-fence" {\n\t\tclaimed, err := e.claimStop(ctx, tx, fact, fact.Issue)'),
    ],
    'daemon/task_reconcile.go': [
        ('"net/http"\n', '"net/http"\n\t"os"\n'),
        ('if issue != nil && (fact.SourceHidden() || issue.StoppedBy != fact.By) {',
         'if issue != nil && (fact.SourceHidden() && ' + mode + ' != "hidden-wake" && ' + mode + ' != "empty-source" || issue.StoppedBy != func() string { if ' + mode + ' == "empty-source" && fact.SourceHidden() { return "" }; return fact.By }()) {'),
    ],
}
overlay = {}
for relative, replacements in changes.items():
    source = module / 'internal' / relative
    text = source.read_text()
    for before, after in replacements:
        if text.count(before) != 1:
            raise RuntimeError('non-unique mutation anchor in ' + relative)
        text = text.replace(before, after, 1)
    target = out / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(text)
    overlay[str(source)] = str(target)
manifest = out / 'overlay.json'
manifest.write_text(json.dumps({'Replace': overlay}))
environment = dict(os.environ, GOMAXPROCS='4', GOMEMLIMIT='5GiB', GOFLAGS='-p=2')
binary = out / 'daemon.test'
subprocess.run(['go', 'test', '-vet=off', '-overlay', str(manifest), '-c', '-o', str(binary), './internal/daemon'], cwd=module, env=environment, check=True)
cases = [
    ('shared-fence', '^TestALateHiddenNoticeDoesNotShareTheManagingParentParksFence$/^hidden_notice_', 'TestALateHiddenNoticeDoesNotShareTheManagingParentParksFence/hidden_notice_'),
    ('hidden-wake', '^TestAHiddenStopNoticeWakesEveryRecordedDescendant$/^hidden_source_', 'TestAHiddenStopNoticeWakesEveryRecordedDescendant/hidden_source_'),
    ('empty-source', '^TestAHiddenStopNoticeWakesEveryRecordedDescendant$/^hidden_source_', 'TestAHiddenStopNoticeWakesEveryRecordedDescendant/hidden_source_'),
]
results = []
for control, pattern, expected in cases:
    command = [str(binary), '-test.v', '-test.timeout=3m', '-test.parallel=4', '-test.run', pattern]
    log = out / (control + '.log')
    with log.open('w') as stream:
        run = subprocess.run(command, cwd=module / 'internal/daemon', env=dict(environment, STOP_HIDDEN_CONTROL=control), stdout=stream, stderr=subprocess.STDOUT)
    text = log.read_text(errors='replace')
    failures = re.findall(r'^\s*--- FAIL: (.*?)(?: \([0-9.]+s\))?$', text, re.M)
    skips = re.findall(r'^\s*--- SKIP: ([^\n]+)', text, re.M)
    observed = run.returncode == 1 and any(expected in case for case in failures) and not skips and 'panic:' not in text and 'no tests to run' not in text
    row = dict(control=control, command=command, exit=run.returncode, failures=failures, skips=skips, expected_behavioral_failure=observed)
    results.append(row)
    print(json.dumps(row), flush=True)
    print(text, flush=True)
    (out / 'results.json').write_text(json.dumps(results, indent=2))
sys.exit(0 if all(row['expected_behavioral_failure'] for row in results) else 1)
