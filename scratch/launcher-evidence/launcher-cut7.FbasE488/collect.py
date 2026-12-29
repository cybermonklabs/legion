import json
from pathlib import Path
import re
import runpy
import subprocess
import sys

root = Path(__file__).resolve().parent
prior = Path('/work/.tmp/launcher-cut5.TPsm1mTS')
name, run, attempt, workflow = sys.argv[1:]
assert re.fullmatch(r'round[56]-(final-\d+|race|p1a|p1b)(?:-retry-\d+)?', name)
round_name, arm, *_ = name.split('-')
if round_name == 'round6' and arm == 'final':
    sha = json.loads((root / 'physical-fix-published.json').read_text())['oid']
else:
    refs = json.loads((root / ('refs.json' if round_name == 'round5' else 'round6-refs.json')).read_text())
    sha = refs['control' if arm == 'final' else arm]
receipt = (prior / f'dispatch-{name}.log').read_text()
assert f'tested={sha}\npacked\nexit=0\n' in receipt
assert f'https://github.com/cybermonklabs/legion/actions/runs/{run}' in receipt
assert attempt == '1'
inspected, = re.findall(r'^workflow=([0-9a-f]{40})$', receipt, re.M)
compare_workflow = runpy.run_path(str(root / 'workflow_objects.py'))['compare']
compare_workflow(inspected, workflow)
read_step = runpy.run_path(str(root / 'run_step.py'))['read_step']
try:
    step = read_step(run, attempt, workflow)
except ValueError as exc:
    sys.exit(f'UNKNOWN: {name} packed {run}: {exc}')
(root / f'{name}.step.json').write_text(json.dumps(step, indent=2) + '\n')
print(f'{name} packed {run} Test exact labels: {step["conclusion"]} in {step["seconds"]:.0f} s', flush=True)
proc = subprocess.run(['python3', '-I', str(prior / 'fetch_run.py'), name, run, attempt], check=False)
if proc.returncode:
    sys.exit(f'UNKNOWN: {name} packed, collector returned {proc.returncode}, 0 verified cases')
folder = prior / name
case_logs = list(folder.rglob('go-cases.jsonl'))
test_logs = list(folder.rglob('test.log'))
print(f'{name} packed artifact walk: {len(case_logs)} case-cap files, {len(test_logs)} test logs', flush=True)
if (arm == 'final' and not case_logs) or (arm != 'final' and not test_logs):
    sys.exit(f'UNKNOWN: {name} has 0 usable case reports')
logs = (folder / 'cache-log.txt').read_text()
cache = (folder / 'cache-receipt.txt').read_text().strip()
if re.search(r'starting.*bazel-remote|cache-r2-|LEGION_CACHE_R2|--remote_cache=', logs, re.I) or not cache.startswith('effective remote endpoints: [];'):
    sys.exit(f'STOP: check for a paid cache path in packed run {run}: {cache}')
assert 'setup-bazel:' in logs and cache == 'effective remote endpoints: []; 0 cached among 8 test results'
proof_file, = folder.rglob('proof.json')
proof = json.loads(proof_file.read_text())
assert proof.get('workflow_sha') == workflow and proof.get('tested_sha') == sha
if proof.get('termination') == 'interrupted' or proof.get('execution_status') == 'unverified':
    sys.exit(f'UNKNOWN: {name} packed {run} is interrupted or unverified, 0 accepted results')
if arm == 'final':
    inspect_paths = runpy.run_path(str(root / 'case_inventory.py'))['inspect_paths']
    label = '//packages/daemon/internal/launcher:launcher_test'
    requested = {label, *(f'{label}_shard_{index}' for index in range(2, 9))}
    try:
        inspect_paths(proof_file.parent, requested)
    except ValueError as exc:
        sys.exit(f'UNKNOWN: {name} packed {run}: {exc}')
print(f'{name} packed {run} workflow={workflow} tested={sha} result={proof.get("execution_status")} certification={proof.get("certification_status")}')
if arm == 'final':
    verifier = ['python3', '-I', str(prior / 'case_times.py'), sha, str(folder)]
elif arm == 'race':
    verifier = ['python3', '-I', str(prior / 'race_result.py'), str(folder), sha, '--targeted']
else:
    verifier = ['python3', '-I', str(root / 'p1_verify.py'), arm, str(folder), sha]
verified = subprocess.run(verifier, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
(root / f'{name}.verified.txt').write_text(verified.stdout)
print(verified.stdout, end='')
verified.check_returncode()
