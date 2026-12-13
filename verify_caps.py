#!/usr/bin/env python3
"""Throwaway verifier: pristine named tests and one-source overlays, never tests modified."""
import hashlib
import json
import os
import pathlib
import re
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent
MODULE = ROOT / 'packages/envoy'
OUT = ROOT / 'caps-evidence'
OUT.mkdir(exist_ok=False)
HEAD = 'f59196ca909775291c641578ffe23cb5c057cb67'
BASES = {
    'pending': ('internal/intake/pending/pending.go', 'TestACopyIdOverItsCapIsRefused'),
    'hooks': ('internal/intake/hooks/hooks.go', 'TestAHookIdOverItsCapRefusesTheList'),
    'reconcile': ('internal/intake/reconcile/reconcile.go', 'TestARepositoryPastGitHubsLimitsWritesNoKey'),
    'sweep': ('internal/intake/sweep/records.go', 'TestAGUIDOverItsCapWritesNoKey'),
}
# name, package family, file, original, replacement, required failing assertion text
MUTANTS = [
    ('pending-copy23', 'pending', None, 'len(copyID) > subjectIDLimit', 'len(copyID) > subjectIDLimit+1', 'parseSubject error = <nil>'),
    ('pending-dot22', 'pending', None, 'if strings.Contains(copyID, ".") {', 'if false && strings.Contains(copyID, ".") {', 'parseSubject error = <nil>'),
    ('pending-refuse-attempt22', 'pending', None, 'len(attempt) > subjectIDLimit', 'len(attempt) >= subjectIDLimit', 'parts at their limits ='),
    ('pending-refuse-copy22', 'pending', None, 'len(copyID) > subjectIDLimit', 'len(copyID) >= subjectIDLimit', 'parts at their limits ='),
    ('pending-attempt23', 'pending', None, 'len(attempt) > subjectIDLimit', 'len(attempt) > subjectIDLimit+1', 'parseSubject error = <nil>'),
    ('pending-token33', 'pending', None, 'if !delivery.ValidToken(delivery.GitHub, token) {', 'if !delivery.ValidToken(delivery.GitHub, token) && !(len(token) == tokenLength+1 && delivery.ValidToken(delivery.GitHub, token[:tokenLength])) {', 'parseSubject error = <nil>'),
    ('hooks-id33', 'hooks', None, 'const hookIDLimit = 32', 'const hookIDLimit = 33', 'Parse error = <nil>'),
    ('reconcile-owner40', 'reconcile', None, 'ownerLimit = 39', 'ownerLimit = 40', 'oversized repository progress read ='),
    ('reconcile-repo101', 'reconcile', None, 'nameLimit  = 100', 'nameLimit  = 101', 'oversized repository progress read ='),
    ('reconcile-no-error-log', 'reconcile', None, 'r.config.Logger.Error("intake reconcile: the covered repository exceeds GitHub\'s owner or name byte limit"', 'r.config.Logger.Warn("intake reconcile: the covered repository exceeds GitHub\'s owner or name byte limit"', 'ERROR line naming owner and name present = false'),
    ('reconcile-refuse-owner39', 'reconcile', None, 'len(owner) > ownerLimit', 'len(owner) >= ownerLimit', 'repository at the limits has no progress'),
    ('reconcile-refuse-repo100', 'reconcile', None, 'len(name) > nameLimit', 'len(name) >= nameLimit', 'repository at the limits has no progress'),
    ('sweep-guid37', 'sweep', None, 'guidLimit = 36', 'guidLimit = 37', 'An error is expected but got nil'),
    ('sweep-no-delivery-error-log', 'sweep', 'internal/intake/sweep/pass.go', 's.logger.Error("intake sweep left out a delivery whose GUID exceeds its byte limit"', 's.logger.Warn("intake sweep left out a delivery whose GUID exceeds its byte limit"', 'ERROR line must name the oversized delivery'),
    ('sweep-index-guid37', 'sweep', None, 'if len(guid) > guidLimit {', 'if len(guid) > guidLimit+1 {', 'An error is expected but got nil'),
    ('sweep-no-index-error-log', 'sweep', None, 's.logger.Error("intake sweep skipped an unreadable index key"', 's.logger.Warn("intake sweep skipped an unreadable index key"', 'a skipped oversized index key must be logged with its key and GUID'),
    ('sweep-refuse-guid36', 'sweep', None, 'guidLimit = 36', 'guidLimit = 35', 'Received unexpected error'),
    ('sweep-no-index-write36', 'sweep', None, 'if want != "" && want != previous {', 'if false && want != "" && want != previous {', 'a GUID at the cap must have an index entry'),
    ('sweep-no-record-write36', 'sweep', None, 'written, err = s.config.Records.Create(RecordKey(guid), data)', 'written, err = uint64(1), error(nil)', 'a GUID at the cap must have a record'),
]


def run(label, family, overlay=None, expected=None):
    relative, test = BASES[family]
    pkg = './' + str(pathlib.Path(relative).parent)
    argv = ['go', 'test', '-json', '-p=1', '-count=1', '-timeout=90s', '-run', '^'+test+'$']
    if overlay:
        argv += ['-overlay='+str(overlay)]
    argv += [pkg]
    env = dict(os.environ, GOMAXPROCS='2')
    with (OUT/(label+'.jsonl')).open('wb') as log:
        process = subprocess.run(argv, cwd=MODULE, env=env, stdout=log, stderr=subprocess.STDOUT, timeout=150)
    raw = (OUT/(label+'.jsonl')).read_text(errors='replace')
    events = []
    for line in raw.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    output = ''.join(e.get('Output','') for e in events)
    failed = [e.get('Test') for e in events if e.get('Action')=='fail' and e.get('Test')]
    passed = [e.get('Test') for e in events if e.get('Action')=='pass' and e.get('Test')]
    started = any(e.get('Action')=='run' and e.get('Test')==test for e in events)
    bad = any(s in raw for s in ('panic:', 'test timed out', 'build failed', '[build failed]', 'signal: killed'))
    skipped = any(e.get('Action')=='skip' for e in events)
    good = (process.returncode==0 and test in passed and not failed) if expected is None else (process.returncode==1 and failed and expected in output)
    good = bool(good and started and not bad and not skipped)
    rec = {'label':label,'family':family,'argv':argv,'exit':process.returncode,'valid':good,'started':started,'skipped':skipped,'panic_timeout_or_build_error':bad,'failing_tests':failed,'expected_assertion':expected,'evidence_lines':[line for line in output.splitlines() if expected and expected in line][:6]}
    (OUT/(label+'.result.json')).write_text(json.dumps(rec,indent=2)+'\n')
    print(json.dumps(rec),flush=True)
    return good


results=[]
for family in BASES:
    results.append(run('pristine-'+family,family))
if not all(results):
    raise SystemExit('pristine test failed; no mutant will be credited')
for name,family,filename,original,replacement,expected in MUTANTS:
    filename = filename or BASES[family][0]
    source = MODULE/filename
    text = source.read_text()
    if text.count(original) != 1:
        raise SystemExit(f'{name}: mutation anchor occurs {text.count(original)} times, expected 1')
    local = OUT/(name+'.go')
    local.write_text(text.replace(original,replacement,1))
    overlay=OUT/(name+'.overlay.json')
    overlay.write_text(json.dumps({'Replace':{str(source):str(local)}}))
    results.append(run(name,family,overlay,expected))
summary={'head':HEAD,'pristine_runs':4,'mutants':len(MUTANTS),'valid_runs':sum(results),'total_runs':len(results),'all_valid':all(results),'source_file_hashes':{f:hashlib.sha256((MODULE/f).read_bytes()).hexdigest() for f in sorted({row[0] for row in BASES.values()} | {'internal/intake/sweep/pass.go'})}}
(OUT/'summary.json').write_text(json.dumps(summary,indent=2)+'\n')
print(json.dumps(summary),flush=True)
raise SystemExit(0 if all(results) else 1)
