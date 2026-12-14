import hashlib
import json
from pathlib import Path
import re
import shlex

BASE = Path('/legion/scratch/tmp/tester-step-row-h22.RYmZ7t')
OUT = BASE / 'remote-artifacts/artifacts/step-row-control-h22'
receipt = json.loads((OUT / 'receipt.json').read_text())
proof = (OUT / 'proof/proof.log').read_text()
daemon = (OUT / 'proof/daemon.log').read_text()
remote = (BASE / 'remote.log').read_text()
launch = json.loads((BASE / 'launch-result.json').read_text())
observations = []
for line in daemon.splitlines():
    if 'H22_STEP_START_ROW_OBSERVATION' in line:
        fields = dict(part.split('=', 1) for part in shlex.split(line) if '=' in part)
        observations.append({'raw': line, 'fields': fields})
snapshot_re = re.compile(r'H22_COMMITTED_STEP_RUNS_(BEFORE_HANDOFF|AFTER_HANDOFF_RETURN) issue=(\S+) tester_rows=(\d+) rows=(.*) read_error=<nil>$')
snapshots = {}
for line in proof.splitlines():
    match = snapshot_re.fullmatch(line)
    if match:
        snapshots[match.group(1)] = {'raw': line, 'issue': match.group(2),
            'tester_rows': int(match.group(3)), 'rows': json.loads(match.group(4))}
checks = []
for item in observations:
    fields = item['fields']
    target = {'generation': int(fields['generation']), 'task': fields['task'],
        'kind': fields['kind'], 'place': int(fields['place']), 'starts': int(fields['starts'])}
    checks.append({'target_step_ref': dict(issue=fields['issue'], **target),
        'claim': fields['claim'], 'removed_rows': int(fields['removed_rows']),
        'transaction_local_remaining_rows': int(fields['remaining_rows']),
        'transaction_local_read_error': fields['read_error'],
        'committed_absent_before': None if 'BEFORE_HANDOFF' not in snapshots else not any(all(row[key] == value for key, value in target.items()) for row in snapshots['BEFORE_HANDOFF']['rows']),
        'committed_absent_after': None if 'AFTER_HANDOFF_RETURN' not in snapshots else not any(all(row[key] == value for key, value in target.items()) for row in snapshots['AFTER_HANDOFF_RETURN']['rows'])})
before = snapshots.get('BEFORE_HANDOFF')
after = snapshots.get('AFTER_HANDOFF_RETURN')
unchanged_committed_rows = None if not before or not after else before['issue'] == after['issue'] and before['rows'] == after['rows']
logged_guard = [line for line in daemon.splitlines() if 'the store holds no such run' in line]
run_files = sorted(BASE.glob('admission.*.json'))
admissions = [json.loads(path.read_text()) for path in run_files]
native_failures = [line for line in receipt['driver_assertions'] if 'POST /legion/v1/claims/ready:' in line or ': run: workflow supervision fact:' in line]
run_record = json.loads((BASE / 'run-record.json').read_text())
summary = {'head': receipt['head'], 'tree': receipt['tree'], 'proof_command': receipt['command'],
    'native_proof_script_exit': receipt['proof_native_exit'], 'native_elapsed_seconds': receipt['elapsed_seconds'],
    'named_test_executed': receipt['named_test_executed'], 'named_test_failed': receipt['named_test_failed'],
    'first_native_driver_failure': native_failures[0] if native_failures else None,
    'all_native_failure_lines': native_failures,
    'collector_first_failure_field_is_informational': receipt['first_failing_driver_assertion'],
    'transaction_local_observations': observations, 'exact_ref_checks': checks,
    'committed_snapshots': snapshots, 'committed_rows_unchanged_after_refusal': unchanged_committed_rows,
    'committed_implementer_run_still_open': None if not after else any(row['run'] == 'open' and 'implementer' in row['claim'] for row in after['rows']),
    'guard_error_logged': logged_guard,
    'guard_causal_path': {'status': 'observed production relaunch start, exact-ref local absence, missing-row guard error and daemon shutdown; handoff and committed-snapshot boundaries unreached',
        'source': 'workflow/steps.go:346,367 -> step_models.go:211 -> record/step_starts.go:488-489; store/commit.go:456,460-461',
        'meaning': 'The restored implementer launch starts attempt 2 of step 2. Its new row is removed and observed absent. The unchanged totals guard names that exact missing run. The daemon logs this supervision fact as its stopping cause. The native driver then fails because claims/ready cannot connect. No handoff was attempted and no committed before/after snapshots were collected.'},
    'collector_error_preserved': 'Original collector raises AssertionError: {} at line111 because its before/after handoff observers were unreached. Its first_failing_driver_assertion field also mistakenly selects an earlier informational healthz log. Both original artifacts remain intact. No proof or fault was rerun.',
    'collector_recorded_missing_row_text_in_client': receipt['missing_row_guard_observed'],
    'runner_native_exit': launch['runner_exit'],
    'one_shot_record': run_record,
    'acceptance_limit': 'Production relaunch row-loss failure is directly observed, but the planned synchronous-handoff and committed-state observations were not reached. This packet claims neither that later boundary nor whole-check acceptance.',
    'remote_exit_markers': [line for line in remote.splitlines() if line.startswith('LEGION_REMOTE_TEST_')],
    'admission_receipts': admissions, 'remote_source_restored': receipt['source_restored'],
    'restored_source_sha256': receipt['restored_source_sha256'],
    'unmodified_driver_assertions_and_seeds': receipt['unmodified_driver_and_seeds'],
    'hashes': {str(path.relative_to(BASE)): hashlib.sha256(path.read_bytes()).hexdigest() for path in [OUT/'proof/proof.log', OUT/'proof/daemon.log', OUT/'receipt.json', BASE/'remote.log', BASE/'launch.log']}}
(BASE / 'native-evidence.json').write_text(json.dumps(summary, indent=2) + '\n')
print(json.dumps(summary, indent=2))
