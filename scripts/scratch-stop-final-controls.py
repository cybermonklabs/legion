#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import subprocess
import sys

root = Path.cwd()
module = root / 'packages/daemon'
out = Path('/work/out/stop-final-controls')
out.mkdir(parents=True, exist_ok=True)
control = 'os.Getenv("STOP_FINAL_CONTROL")'
source = module / 'internal/daemon/task_reconcile.go'
text = source.read_text()
replacements = [
    ('"net/http"\n', '"net/http"\n\t"os"\n'),
    ('hold := provenHold{by: current.StoppedBy, seq: current.StopSeq}',
     'hold := provenHold{by: current.StoppedBy, seq: current.StopSeq}\n\tif ' + control + ' == "cursor" && hold.by == key { hold.seq = max(hold.seq, current.LastDispatchSeq) }\n\tif ' + control + ' == "known" && current.StopSeq > 0 { return provenHold{}, nil }'),
    ('stops := head.Type == intake.StopReachedEventType',
     'stops := head.Type == intake.StopReachedEventType && (' + control + ' != "matching" || matches)'),
    ('stops = change.Parked || change.RemovedLabel',
     'stops = change.Parked || change.RemovedLabel && ' + control + ' != "label"'),
    ('if current.StoppedBy == existing.by {',
     'if current.StoppedBy == existing.by && ' + control + ' != "transaction-proof" {'),
    ('if _, err := q.work.records.MarkStopped(ctx, tx, []string{stop.Issue}, stop.By); err != nil {\n\t\t\treturn err\n\t\t}',
     'if ' + control + ' != "actor" {\n\t\tif _, err := q.work.records.MarkStopped(ctx, tx, []string{stop.Issue}, stop.By); err != nil {\n\t\t\treturn err\n\t\t}\n\t\t}'),
]
for before, after in replacements:
    if text.count(before) != 1:
        raise RuntimeError('non-unique mutation anchor: ' + before)
    text = text.replace(before, after, 1)
target = out / source.name
target.write_text(text)
manifest = out / 'overlay.json'
manifest.write_text(json.dumps({'Replace': {str(source): str(target)}}))
environment = dict(os.environ, GOMAXPROCS='4', GOMEMLIMIT='5GiB', GOFLAGS='-p=2')
binary = out / 'daemon.test'
subprocess.run(['go', 'test', '-vet=off', '-overlay', str(manifest), '-c', '-o', str(binary), './internal/daemon'], cwd=module, env=environment, check=True)
cases = [
    ('cursor', '^TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog$/^the_own_park_below_todo_', 'the_own_park_below_todo_'),
    ('known', '^TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog$/^a_known_(own|ancestor)_hold_still_reads_', 'a_known_'),
    ('transaction-proof', '^TestANativeTodoBeforeALaterStopStaysHeldWhenTheLaterNoticeArrivesFirst$', 'TestANativeTodoBeforeALaterStopStaysHeldWhenTheLaterNoticeArrivesFirst'),
    ('matching', '^TestANativeTodoBeforeALaterStopStaysHeldWhenTheLaterNoticeArrivesFirst$/^a_named_own-project_holder_', 'a_named_own-project_holder_'),
    ('label', '^TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog$/^(a_known_own|an_own)_hold_still_reads_the_later_label_removal$', 'hold_still_reads_the_later_label_removal'),
    ('actor', '^TestANativeSessionTodoKeepsTheAncestorStopThatReachedItsOwnPark$/^(the_own-project_walk|a_named_notice_reaches_a_parked|a_hidden_notice_reaches_a_parked)', 'TestANativeSessionTodoKeepsTheAncestorStopThatReachedItsOwnPark'),
]
results = []
for name, pattern, expected in cases:
    command = [str(binary), '-test.v', '-test.timeout=3m', '-test.parallel=4', '-test.run', pattern]
    log = out / (name + '.log')
    with log.open('w') as stream:
        run = subprocess.run(command, cwd=module / 'internal/daemon', env=dict(environment, STOP_FINAL_CONTROL=name), stdout=stream, stderr=subprocess.STDOUT)
    text = log.read_text(errors='replace')
    failed = re.findall(r'^\s*--- FAIL: ([^\n]+)', text, re.M)
    passed = re.findall(r'^\s*--- PASS: ([^\n]+)', text, re.M)
    valid = run.returncode == 1 and any(expected in case for case in failed) and 'panic:' not in text and 'no tests to run' not in text
    row = dict(control=name, exit=run.returncode, failed=failed, passed=passed, expected_failure_observed=valid)
    results.append(row)
    print(json.dumps(row), flush=True)
    if not valid:
        print(text, flush=True)
    (out / 'results.json').write_text(json.dumps(results, indent=2))
sys.exit(0 if all(row['expected_failure_observed'] for row in results) else 1)
