import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

HEAD = '4d76fddc5d589b3f763b508db52242142f0d3952'
TREE = '85c2d1309e8aebea6455061417d0bfe3e7b3ed47'
TARGET = 'packages/daemon/internal/workflow/steps.go'
TEST = 'TestABehindCompletionIsDecidedByItsHeadAndTheMoveThatRaisedTheEntryLive'
SCRIPT = 'scripts/e2e/behind-entry-fence.sh'
OUT = Path('/work/artifacts/step-row-control-h22')
OUT.mkdir(parents=True, exist_ok=True)
INPUT = Path(__file__).parent
META = json.loads((INPUT / 'inputs.json').read_text())

def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()

def sha(data):
    return hashlib.sha256(data).hexdigest()

assert git('rev-parse', 'HEAD') == HEAD
assert git('rev-parse', 'HEAD^{tree}') == TREE
assert not git('status', '--porcelain')
original = Path(TARGET).read_bytes()
assert sha(original) == META['original_sha256']
patch = INPUT / 'missing-step-start-row.patch'
assert sha(patch.read_bytes()) == META['patch_sha256']
observer_patch = INPUT / 'committed-row-observer.patch'
assert sha(observer_patch.read_bytes()) == META['observer_patch_sha256']
driver_target = 'packages/daemon/internal/daemon/behind_entry_fence_live_test.go'
driver_original = Path(driver_target).read_bytes()
assert sha(driver_original) == META['observer_original_sha256']
applied = []
unchanged = {name: sha(Path(name).read_bytes()) for name in [SCRIPT,
    'scripts/e2e/lib/live-daemon-proof.sh',
    'packages/daemon/internal/daemon/behind_entry_fence_live_test.go',
    'packages/daemon/internal/daemon/live_issue_proof_test.go',
    'packages/daemon/internal/daemon/seed_at_test.go',
    'packages/daemon/internal/record/recordtest/recordtest.go',
    'packages/daemon/internal/record/step_starts.go']}
for name in ['missing-step-start-row.patch', 'committed-row-observer.patch', 'inputs.json', 'control-driver.py']:
    shutil.copy2(INPUT / name, OUT / name)
(OUT / 'original-steps.go').write_bytes(original)
receipt = {'head': HEAD, 'tree': TREE, 'fault': META['fault'], 'observer': META['observer'],
    'patch_sha256': META['patch_sha256'], 'unchanged_source_sha256': unchanged,
    'run': os.environ.get('RT_RUN'), 'command': ['bash', SCRIPT], 'proof_native_exit': None,
    'source_restored': False}
print('SOURCE', HEAD, 'TREE', TREE, flush=True)
print('MUTATION', json.dumps(META), flush=True)
try:
    for change in [patch, observer_patch]:
        subprocess.run(['git', 'apply', '--check', str(change)], check=True)
        subprocess.run(['git', 'apply', str(change)], check=True)
        applied.append(change)
    assert sha(Path(TARGET).read_bytes()) == META['mutated_sha256']
    assert sha(Path(driver_target).read_bytes()) == META['observer_mutated_sha256']
    assert git('diff', '--name-only').splitlines() == sorted([TARGET, driver_target])
    (OUT / 'executed.diff').write_text(git('diff', '--binary') + '\n')
    (OUT / 'mutated-steps.go').write_bytes(Path(TARGET).read_bytes())
    env = dict(os.environ, BEHIND_ENTRY_FENCE_EVIDENCE_DIR=str(OUT / 'proof'), GOMAXPROCS='2')
    started = time.monotonic()
    print('COMMAND', json.dumps(receipt['command']), flush=True)
    with (OUT / 'command.log').open('w') as log:
        ran = subprocess.run(receipt['command'], stdout=log, stderr=subprocess.STDOUT, env=env)
    receipt.update(proof_native_exit=ran.returncode, elapsed_seconds=time.monotonic() - started)
    print((OUT / 'command.log').read_text(), end='', flush=True)
    proof_file = OUT / 'proof/proof.log'
    daemon_file = OUT / 'proof/daemon.log'
    proof = proof_file.read_text() if proof_file.exists() else ''
    daemon = daemon_file.read_text() if daemon_file.exists() else ''
    observations = [line for line in daemon.splitlines() if 'H22_STEP_START_ROW_OBSERVATION' in line]
    assertions = [line for line in proof.splitlines() if re.search(r'behind_entry_fence_live_test.go:\d+:', line)]
    committed_reads = [line for line in proof.splitlines() if line.startswith('H22_COMMITTED_STEP_RUNS_')]
    receipt.update(named_test_executed=('=== RUN   ' + TEST) in proof,
        named_test_failed=('--- FAIL: ' + TEST + ' (') in proof,
        observations=observations, driver_assertions=assertions,
        committed_state_observations=committed_reads,
        first_failing_driver_assertion=assertions[0] if assertions else None,
        missing_row_guard_observed='the store holds no such run' in proof,
        timed_out='timed out' in proof or 'test timed out' in proof)
finally:
    for change in reversed(applied):
        subprocess.run(['git', 'apply', '--reverse', str(change)], check=True)
    receipt['source_restored'] = (Path(TARGET).read_bytes() == original and
        Path(driver_target).read_bytes() == driver_original and not git('status', '--porcelain'))
    receipt['restored_source_sha256'] = sha(Path(TARGET).read_bytes())
    receipt['unmodified_driver_and_seeds'] = all(sha(Path(name).read_bytes()) == digest for name, digest in unchanged.items())
    (OUT / 'receipt.json').write_text(json.dumps(receipt, indent=2) + '\n')
    print('NATIVE-CONTROL-RECEIPT', json.dumps(receipt), flush=True)
    hashes = {str(path.relative_to(OUT)): sha(path.read_bytes()) for path in sorted(OUT.rglob('*')) if path.is_file()}
    (OUT / 'sha256.json').write_text(json.dumps(hashes, indent=2) + '\n')
    for name in ['receipt.json', 'sha256.json', 'missing-step-start-row.patch', 'committed-row-observer.patch', 'proof/proof.log', 'proof/daemon.log', 'proof/transcript.log', 'command.log']:
        path = OUT / name
        if path.exists() and os.environ.get('RT_STORE'):
            subprocess.run([os.environ['RT_STORE'], 'put', str(path), 'step-row-control-h22/' + name], check=True)

observed_missing = any('removed_rows=1' in line and 'remaining_rows=0' in line and 'read_error=<nil>' in line for line in receipt['observations'])
expected_failure = any("the implementer's completion = 500" in line and 'want 200' in line and 'the store holds no such run' in line for line in receipt['driver_assertions'])
snapshot_re = re.compile(r'H22_COMMITTED_STEP_RUNS_(BEFORE_HANDOFF|AFTER_HANDOFF_RETURN) issue=(\S+) tester_rows=(\d+) rows=(.*) read_error=<nil>$')
snapshots = {}
for line in receipt['committed_state_observations']:
    match = snapshot_re.fullmatch(line)
    if match:
        snapshots[match.group(1)] = {'issue': match.group(2), 'tester_rows': int(match.group(3)), 'rows': json.loads(match.group(4))}
assert set(snapshots) == {'BEFORE_HANDOFF', 'AFTER_HANDOFF_RETURN'}, snapshots
assert snapshots['BEFORE_HANDOFF'] == snapshots['AFTER_HANDOFF_RETURN'], snapshots
assert snapshots['AFTER_HANDOFF_RETURN']['tester_rows'] == 0, snapshots
assert any(row['run'] == 'open' for row in snapshots['AFTER_HANDOFF_RETURN']['rows']), snapshots
assert receipt['proof_native_exit'] == 1, receipt
assert receipt['named_test_executed'] and receipt['named_test_failed'], receipt
assert observed_missing and expected_failure and not receipt['timed_out'], receipt
assert receipt['source_restored'] and receipt['unmodified_driver_and_seeds'], receipt
print('EXPECTED-NEGATIVE-EVIDENCE-COLLECTED proof_native_exit=1; collector_exit=0; parent owns qualification', flush=True)
