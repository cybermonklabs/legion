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
out = Path(tempfile.mkdtemp(prefix='launcher-final-controls-'))
mode = 'os.Getenv("KEEPER_SOURCE_CONTROL")'
changes = {
    'ompsessions/keeper.go': [
        ('"fmt"\n', '"fmt"\n\t"os"\n'),
        ('if held == Absent || held != saved {\n\t\treturn &MovedError{Path: path, Saved: saved, Held: held}',
         'if (held == Absent || held != saved) && ' + mode + ' != "source-fence" {\n\t\treturn &MovedError{Path: path, Saved: saved, Held: held}'),
    ],
    'ompsessions/keeper_sources.go': [
        ('"fmt"\n', '"fmt"\n\t"os"\n'),
        ('!savedWhole || !pending && len(known) == 0 || local.Comparison == KeeperTranscriptDiverged',
         '!savedWhole || (!pending && len(known) == 0 && ' + mode + ' != "settled-empty") || local.Comparison == KeeperTranscriptDiverged'),
        ('case whole && local.Comparison == KeeperTranscriptCovered && bytes.HasPrefix(known, list):',
         'case whole && (local.Comparison == KeeperTranscriptCovered || ' + mode + ' == "short-list") && bytes.HasPrefix(known, list):'),
    ],
    'launcher/claude_sources.go': [
        ('f.seen = want\n\tif pending || whole',
         'if ' + mode + ' != "restore-growth" { f.seen = want }\n\tif pending || whole'),
    ],
    'launcher/claude.go': [
        ('case adopted:\n\t\treturn k.saveChanges(ctx, f)',
         'case adopted:\n\t\tif ' + mode + ' == "adopt-no-repeat" { return nil }\n\t\treturn k.saveChanges(ctx, f)'),
        ('file, err := rolefile.OpenRegular(unix.AT_FDCWD, f.path, f.path, unix.O_RDONLY, 0)',
         'if ' + mode + ' == "sources-before-words" && f == k.transcript {\n\t\tif err := k.saveSources(ctx, f); err != nil { return err }\n\t}\n\tfile, err := rolefile.OpenRegular(unix.AT_FDCWD, f.path, f.path, unix.O_RDONLY, 0)'),
        ('if f.extends && f == k.transcript {\n\t\tk.rewrites++\n\t}\n\tf.extends, f.recheck, f.confirmed = false, false, confirmedPrefix{}',
         'if ' + mode + ' != "rewrite-state" {\n\t\tif f.extends && f == k.transcript { k.rewrites++ }\n\t\tf.extends, f.recheck, f.confirmed = false, false, confirmedPrefix{}\n\t}'),
    ],
}
overlay = {}
for relative, replacements in changes.items():
    source = module / 'internal' / relative
    text = source.read_text()
    for before, after in replacements:
        if text.count(before) != 1:
            raise RuntimeError('non-unique source control anchor: ' + relative + ': ' + before)
        text = text.replace(before, after, 1)
    target = out / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(text)
    overlay[str(source)] = str(target)
manifest = out / 'overlay.json'
manifest.write_text(json.dumps({'Replace': overlay}))
env = dict(os.environ, GOMAXPROCS='4', GOMEMLIMIT='5GiB', GOFLAGS='-p=2')
cases = [
    ('source-fence', 'ompsessions', 'TestKeeperTranscriptWritesAndReceiptsRequireTheConfirmedSourceLength'),
    ('settled-empty', 'launcher', 'TestClaudeKeeperSettledEmptySourceRowCannotAdoptAnOlderWholeList'),
    ('short-list', 'launcher', 'TestClaudeKeeperOwnedSaveMarksAWholeLineCutBeforeAdvancing'),
    ('restore-growth', 'launcher', 'TestClaudeKeeperRestoreRemembersGrowthBeforeTheLocalListIsCutBack'),
    ('adopt-no-repeat', 'launcher', 'TestClaudeKeeperAdoptionRepeatsTheWordsThenSourcesRead'),
    ('sources-before-words', 'launcher', 'TestClaudeKeeperReadsTranscriptBytesBeforeSavingTheirSources'),
    ('rewrite-state', 'launcher', 'TestClaudeKeeperFailedSourceSaveCannotRestoreTheOldPrefixAfterARewrite'),
]
results = []
for package in dict.fromkeys(row[1] for row in cases):
    binary = out / (package + '.test')
    subprocess.run(['go', 'test', '-vet=off', '-overlay', str(manifest), '-c', '-o', str(binary), './internal/' + package], cwd=module, env=env, check=True)
    for control, selected, expected in cases:
        if selected != package:
            continue
        command = [str(binary), '-test.v', '-test.timeout=3m', '-test.parallel=4', '-test.run', '^' + expected + '$']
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
