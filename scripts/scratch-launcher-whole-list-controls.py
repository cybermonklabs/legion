#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import subprocess
import sys

root = Path.cwd()
module = root / 'packages/daemon'
out = Path('/work/out/launcher-source-controls')
out.mkdir(parents=True, exist_ok=True)
mode = 'os.Getenv("KEEPER_SOURCE_CONTROL")'
changes = {
    'ompsessions/keeper.go': [
        ('"fmt"\n', '"fmt"\n\t"os"\n'),
        ('if held == Absent || held != saved {\n\t\treturn &MovedError{Path: path, Saved: saved, Held: held}',
         'if (held == Absent || held != saved) && ' + mode + ' != "source-fence" {\n\t\treturn &MovedError{Path: path, Saved: saved, Held: held}'),
    ],
    'launcher/claude_sources.go': [
        ('if f.recheck || len(f.pending) > 0 {',
         'if ' + mode + ' == "lost-first-list" && k.sourcesPending { return nil }\n\tif f.recheck || len(f.pending) > 0 {'),
        ('if valid && len(list) <= ompsessions.KeeperSourcesMaxBytes && len(local) > 0 && bytes.HasPrefix(local, known) {',
         'if ' + mode + ' == "restore-growth" { return writeRestored(f.path, row, nil) }\n\tif valid && len(list) <= ompsessions.KeeperSourcesMaxBytes && len(local) > 0 && bytes.HasPrefix(local, known) {'),
    ],
    'launcher/claude.go': [
        ('return os.SameFile(before, now) && (now.Size() > before.Size() || now.Size() == before.Size() && now.ModTime().Equal(before.ModTime()))',
         'return ' + mode + ' == "transcript-identity" || os.SameFile(before, now) && (now.Size() > before.Size() || now.Size() == before.Size() && now.ModTime().Equal(before.ModTime()))'),
        ('return os.SameFile(before, now) && before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())',
         'return ' + mode + ' == "transcript-identity" || os.SameFile(before, now) && before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())'),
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
    ('source-fence', 'ompsessions', '^TestKeeperTranscriptWritesAndReceiptsRequireTheConfirmedSourceLength$', 'TestKeeperTranscriptWritesAndReceiptsRequireTheConfirmedSourceLength'),
    ('lost-first-list', 'launcher', '^TestClaudeKeeperSettlesALostWholeListBeforeSavingBesideACut$/^first_list_true$', 'TestClaudeKeeperSettlesALostWholeListBeforeSavingBesideACut/first_list_true'),
    ('restore-growth', 'launcher', '^TestClaudeKeeperRestoreRetainsSourceGrowthAfterItsLocalSnapshot$/^sources_first_true_divergent_false$', 'TestClaudeKeeperRestoreRetainsSourceGrowthAfterItsLocalSnapshot/sources_first_true_divergent_false'),
    ('transcript-identity', 'launcher', '^TestClaudeKeeperDefersATranscriptReplacedWhileItsListIsSaved$/^append_only_false$', 'TestClaudeKeeperDefersATranscriptReplacedWhileItsListIsSaved/append_only_false'),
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
            run = subprocess.run(command, cwd=module / 'internal' / package, env=dict(env, KEEPER_SOURCE_CONTROL=control), stdout=stream, stderr=subprocess.STDOUT)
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
