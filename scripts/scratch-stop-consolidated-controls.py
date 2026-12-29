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
out = Path(tempfile.mkdtemp(prefix='stop-consolidated-controls-'))
mode = 'os.Getenv("STOP_CONSOLIDATED_CONTROL")'
changes = {
    'daemon/task_reconcile.go': [
        ('"net/http"\n', '"net/http"\n\t"os"\n'),
        ('stops = matches', 'stops = matches || ' + mode + ' == "other-source" && head.Type == intake.StopReachedEventType'),
        ('if err == nil && fact.Seq > 0 && !change.ParentParked {', 'if err == nil && fact.Seq > 0 && (!change.ParentParked || ' + mode + ' == "native-park") {'),
    ],
    'workflow/linger.go': [
        ('"fmt"\n', '"fmt"\n\t"os"\n'),
        ('if !in.SparesIssue && in.By == in.Issue && in.BySeq > 0 {', 'if (!in.SparesIssue || ' + mode + ' == "workflow-park") && in.By == in.Issue && in.BySeq > 0 {'),
    ],
}
overlay = {}
for relative, replacements in changes.items():
    source = module / 'internal' / relative
    text = source.read_text()
    for before, after in replacements:
        if text.count(before) != 1:
            raise RuntimeError('non-unique source control anchor: ' + relative)
        text = text.replace(before, after, 1)
    target = out / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(text)
    overlay[str(source)] = str(target)
manifest = out / 'overlay.json'
manifest.write_text(json.dumps({'Replace': overlay}))
env = dict(os.environ, GOMAXPROCS='4', GOMEMLIMIT='5GiB', GOFLAGS='-p=2')
cases = [
    ('other-source', 'daemon', '^TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog$/^another_source', 'TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog/another_source'),
    ('native-park', 'daemon', '^TestAManagingParentParkKeepsTheAncestorHoldSequence$/^hidden_ancestor', 'TestAManagingParentParkKeepsTheAncestorHoldSequence/hidden_ancestor'),
    ('workflow-park', 'workflow', '^TestAStopThatSparesItsRecipientKeepsItsEarlierHoldSequence$/^LEGION-209$', 'TestAStopThatSparesItsRecipientKeepsItsEarlierHoldSequence/LEGION-209'),
]
results = []
for package in dict.fromkeys(row[1] for row in cases):
    binary = out / (package + '.test')
    subprocess.run(['go', 'test', '-vet=off', '-overlay', str(manifest), '-c', '-o', str(binary), './internal/' + package], cwd=module, env=env, check=True)
    for control, selected, pattern, expected in cases:
        if selected != package:
            continue
        command = [str(binary), '-test.v', '-test.timeout=3m', '-test.parallel=4', '-test.run', pattern]
        log = out / (control + '.log')
        with log.open('w') as stream:
            run = subprocess.run(command, cwd=module / 'internal' / package, env=dict(env, STOP_CONSOLIDATED_CONTROL=control), stdout=stream, stderr=subprocess.STDOUT)
        text = log.read_text(errors='replace')
        failures = re.findall(r'^\s*--- FAIL: (.*?)(?: \([0-9.]+s\))?$', text, re.M)
        skips = re.findall(r'^\s*--- SKIP: ([^\n]+)', text, re.M)
        observed = run.returncode == 1 and any(expected in name for name in failures) and not skips and 'panic:' not in text and 'no tests to run' not in text
        row = dict(control=control, exit=run.returncode, failures=failures, expected_behavioral_failure=observed, command=command)
        results.append(row)
        print(json.dumps(row), flush=True)
        print(text, flush=True)
        (out / 'results.json').write_text(json.dumps(results, indent=2))
sys.exit(0 if all(row['expected_behavioral_failure'] for row in results) else 1)
