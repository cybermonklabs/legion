#!/usr/bin/env python3
"""Compile each isolated Go overlay and require its named, unchanged assertion to fail."""

import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit


HERE = Path(__file__).resolve().parent


class InvalidControl(Exception):
    pass


def require(condition, message):
    if not condition:
        raise InvalidControl(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def arguments():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--workspace', type=Path, default=Path.cwd(),
                        help='Repository root. The remote route executes --sh from this directory.')
    parser.add_argument('--manifest', type=Path, default=HERE / 'manifest.json')
    parser.add_argument('--output', type=Path,
                        help='New evidence directory. The default is a fresh directory under the runner directory.')
    parser.add_argument('--control', action='append', default=[], metavar='ID',
                        help='Run only this control. Repeat to select more controls.')
    parser.add_argument('--jobs', type=int, default=2, help='Go compiler parallelism, default 2.')
    parser.add_argument('--parallel', type=int, default=24,
                        help='Go test slots. Boundary rows launch subtests that need more than one slot.')
    parser.add_argument('--timeout', default='150s', help='Timeout for one narrow test invocation.')
    return parser.parse_args()


def prepare_environment(output, database):
    env = dict(os.environ)
    for name in ('OMP_SESSION_SQL_DSN_FILE', 'OMP_SESSION_SQL_DSN', 'OMP_SESSION_STORAGE',
                 'ENVOY_TEST_GO_OVERLAY', 'ENVOY_TEST_BINARIES', 'GOFLAGS',
                 'DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET', 'TEST_SRCDIR', 'TEST_WORKSPACE',
                 'TEST_TARGET', 'LEGION_TEST_CHECKOUT', 'RUNFILES_DIR', 'RUNFILES_MANIFEST_FILE',
                 'LEGION_DEADLINE_END', 'TEST_TIMEOUT'):
        env.pop(name, None)
    scratch = output / 'tmp'
    scratch.mkdir()
    env.update(DISPATCH_TEST_DATABASE_URL=database, TMPDIR=str(scratch), GOTMPDIR=str(scratch))
    return env


def run_command(command, cwd, env, log_path):
    print('command: ' + shlex.join(command), flush=True)
    started = time.monotonic()
    with log_path.open('wb') as log:
        process = subprocess.Popen(command, cwd=cwd, env=env, stdout=subprocess.PIPE,
                                   stderr=subprocess.STDOUT, start_new_session=True)
        try:
            while chunk := process.stdout.read(65536):
                log.write(chunk)
                log.flush()
                sys.stdout.buffer.write(chunk)
                sys.stdout.buffer.flush()
            code = process.wait()
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait()
            process.stdout.close()
    return {'command': command, 'cwd': str(cwd), 'exit': code,
            'seconds': round(time.monotonic() - started, 3), 'log': str(log_path),
            'log_sha256': digest(log_path.read_bytes())}


def prepare_overlay(row, manifest, workspace, directory):
    changed = {}
    identities = {}
    for edit in row['edits']:
        relative = edit['path']
        path = workspace / relative
        require(path.resolve().is_relative_to(workspace), f'{relative}: source escapes the workspace')
        if relative not in changed:
            original = path.read_bytes()
            expected = manifest['originals'][relative]['sha256']
            require(digest(original) == expected, f'{relative}: source differs from the prepared snapshot')
            changed[relative] = original
            identities[relative] = {'original_sha256': expected}
        old, new = edit['old'].encode(), edit['new'].encode()
        require(old and old != new and changed[relative].count(old) == 1,
                f'{row["id"]}: mutation anchor no longer occurs exactly once in {relative}')
        changed[relative] = changed[relative].replace(old, new, 1)
    replacements = {}
    for relative, data in changed.items():
        destination = directory / 'source' / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_bytes(data)
        replacements[str(workspace / relative)] = str(destination)
        identities[relative]['mutated_sha256'] = digest(data)
    overlay = directory / 'overlay.json'
    overlay.write_text(json.dumps({'Replace': replacements}, indent=2) + '\n')
    return overlay, identities


def classify(run, expected, package):
    text = Path(run['log']).read_text(errors='replace')
    events, malformed = [], []
    for number, line in enumerate(text.splitlines(), 1):
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            malformed.append(number)
    issues = []
    if malformed:
        issues.append(f'invalid test2json output on lines {malformed}')
    messages, terminals, started = {}, {}, []
    package_terminals = []
    for event in events:
        if event.get('Package') != package:
            continue
        name, action = event.get('Test'), event.get('Action')
        if name:
            messages.setdefault(name, []).append(event.get('Output', ''))
            if action == 'run':
                started.append(name)
            if action in ('pass', 'fail', 'skip'):
                if name in terminals:
                    issues.append(f'duplicate terminal result for {name}')
                terminals[name] = action
        elif action in ('pass', 'fail', 'skip'):
            package_terminals.append(action)
        if action in ('build-fail', 'build-output'):
            issues.append('build failure in Go events')
    target = expected['test']
    allowed = {'/'.join(target.split('/')[:i]) for i in range(1, len(target.split('/')) + 1)}
    for name in set(started) | set(terminals):
        if name not in allowed:
            issues.append(f'another row ran: {name}')
    for name in started:
        if name not in terminals:
            issues.append(f'no terminal result for {name}')
    for name, action in terminals.items():
        if action == 'skip':
            issues.append(f'skipped row: {name}')
        if action == 'fail' and name not in allowed:
            issues.append(f'another row failed: {name}')
    if target not in started or target not in terminals:
        issues.append(f'the named row did not complete: {target}')
    row_text = ''.join(messages.get(target, []))
    matches = []
    for pattern in expected['required_diagnostics']:
        found = re.search(pattern, row_text)
        if found:
            matches.append(found.group())
    if re.search(r'panic:|fatal error:|test timed out after|\[build failed\]', text):
        issues.append('panic, timeout, or build failure in test output')
    for line in row_text.splitlines():
        if re.search(r'\w+_test\.go:\d+: ', line) and re.search(
                r'a run failed for another reason than a rule:|'
                r'build the shared base:|build the base:|prepare the judged schema:|'
                r'drop the row.s copy of the base:|no committed|observer failed', line):
            issues.append('the named row also reported a setup or observation failure')
    if issues:
        status = 'invalid'
    elif terminals[target] == 'pass' and run['exit'] == 0 and package_terminals == ['pass']:
        status = 'missed'
    elif (terminals[target] == 'fail' and run['exit'] == 1 and package_terminals == ['fail']
          and len(matches) == len(expected['required_diagnostics'])):
        status = 'detected'
    else:
        status = 'invalid'
        issues.append('the exit, row result, or expected assertion did not match the control')
    return {'status': status, 'test': target, 'selector': expected['selector'],
            'expected_assertion': expected['assertion'], 'matched_diagnostics': matches,
            'test_results': terminals, 'package_results': package_terminals, 'issues': issues, **run}


def unchanged(workspace, identities):
    for relative, identity in identities.items():
        require(digest((workspace / relative).read_bytes()) == identity['original_sha256'],
                f'{relative}: checkout source changed while the control ran')


def interrupt(signum, _frame):
    raise InvalidControl(f'runner interrupted by signal {signum}')


def main():
    args = arguments()
    workspace = args.workspace.resolve()
    manifest = json.loads(args.manifest.read_text())
    require((workspace / 'packages/envoy/go.mod').is_file(), '--workspace must name the repository root')
    for relative, expected in manifest['assertion_sources'].items():
        require(digest((workspace / relative).read_bytes()) == expected,
                f'{relative}: an existing assertion file changed after preparation')
    require(args.jobs > 0 and args.parallel > 1, '--jobs must be positive and --parallel must exceed one')
    database = os.environ.get('DISPATCH_TEST_DATABASE_URL', '')
    parsed = urlsplit(database)
    require(parsed.scheme in ('postgres', 'postgresql') and bool(parsed.hostname),
            'DISPATCH_TEST_DATABASE_URL must name an isolated PostgreSQL 18 server')
    require(not os.environ.get('DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET'),
            'unset DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET before negative controls')
    known = {row['id'] for row in manifest['controls']}
    require(set(args.control) <= known, 'unknown control ID: ' + ', '.join(sorted(set(args.control) - known)))
    selected = [row for row in manifest['controls'] if not args.control or row['id'] in args.control]
    if args.output:
        output = args.output.resolve()
        output.mkdir(parents=True, exist_ok=False)
    else:
        output = Path(tempfile.mkdtemp(prefix='run-', dir=HERE))
    env = prepare_environment(output, database)
    summary = {'status': 'running', 'started': datetime.now(timezone.utc).isoformat(),
               'workspace': str(workspace), 'manifest_sha256': digest(args.manifest.read_bytes()),
               'results': [], 'not_run': [row['id'] for row in selected]}

    def save():
        (output / 'summary.json').write_text(json.dumps(summary, indent=2) + '\n')

    save()
    print(f'evidence: {output}', flush=True)
    code = 0
    for row in selected:
        directory = output / row['id']
        directory.mkdir()
        entry = {'id': row['id'], 'control': row['control'], 'status': 'invalid', 'runs': []}
        summary['results'].append(entry)
        summary['not_run'].remove(row['id'])
        try:
            overlay, identities = prepare_overlay(row, manifest, workspace, directory)
            identities.update({
                relative: {'original_sha256': expected}
                for relative, expected in manifest['assertion_sources'].items()
            })
            entry['source_identity'] = identities
            entry['overlay'] = str(overlay)
            child = directory / 'runfiles' / 'dispatch-migration-locks'
            child.parent.mkdir()
            build_env = dict(env)
            build_env.pop('ENVOY_TEST_GO_OVERLAY', None)
            child_command = ['go', 'build', '-p', str(args.jobs), '-buildvcs=false',
                             '-overlay', str(overlay), '-o', str(child), './cmd/dispatch-migration-locks']
            entry['child_compile'] = run_command(child_command, workspace / 'packages/envoy', build_env,
                                                 directory / 'child-compile.log')
            require(entry['child_compile']['exit'] == 0, 'apply child compilation failed')
            binary = directory / 'locks.test'
            test_command = ['go', 'test', '-c', '-p', str(args.jobs), '-vet=off', '-buildvcs=false',
                            '-overlay', str(overlay), '-o', str(binary), './cmd/dispatch-migration-locks']
            entry['test_compile'] = run_command(test_command, workspace / 'packages/envoy', build_env,
                                                directory / 'test-compile.log')
            require(entry['test_compile']['exit'] == 0, 'test harness compilation failed')
            run_env = dict(env)
            run_env['TEST_SRCDIR'] = str(child.parent)
            run_env['ENVOY_TEST_BINARIES'] = json.dumps({
                'command': 'dispatch-migration-locks',
                'binaries': [{'flags': [], 'path': child.name}],
            })
            tests = row['runs'] or [row]
            for number, expected in enumerate(tests, 1):
                command = ['go', 'tool', 'test2json', '-p', manifest['package'], '-t', str(binary),
                           '-test.v=test2json', '-test.paniconexit0', '-test.count=1',
                           '-test.parallel=' + str(args.parallel), '-test.timeout=' + args.timeout,
                           '-test.run=' + expected['selector']]
                observed = run_command(command, workspace / manifest['command_dir'], run_env,
                                       directory / f'row-{number}.jsonl')
                outcome = classify(observed, expected, manifest['package'])
                entry['runs'].append(outcome)
                unchanged(workspace, identities)
                save()
                print(f'{row["id"]} {expected["test"]}: {outcome["status"]}', flush=True)
                if outcome['status'] != 'detected':
                    break
            statuses = [run['status'] for run in entry['runs']]
            entry['status'] = ('detected' if len(statuses) == len(tests) and all(s == 'detected' for s in statuses)
                               else 'missed' if 'missed' in statuses else 'invalid')
        except (InvalidControl, OSError, ValueError, KeyError) as error:
            entry['error'] = str(error)
            entry['status'] = 'invalid'
            if 'source_identity' in entry:
                try:
                    unchanged(workspace, entry['source_identity'])
                except (InvalidControl, OSError) as changed_error:
                    entry['error'] += '; ' + str(changed_error)
        save()
        print(f'{row["id"]}: {entry["status"]}', flush=True)
        if entry['status'] != 'detected':
            code = 1
            break
    summary['status'] = 'detected' if code == 0 else 'stopped'
    summary['ended'] = datetime.now(timezone.utc).isoformat()
    save()
    print('| Control | Result | Full evidence |', flush=True)
    print('|---|---|---|', flush=True)
    for entry in summary['results']:
        print(f'| {entry["id"]} | {entry["status"]} | {output / entry["id"]} |', flush=True)
    for id in summary['not_run']:
        print(f'| {id} | not run after stop | |', flush=True)
    print(f'summary: {output / "summary.json"}', flush=True)
    return code


if __name__ == '__main__':
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, interrupt)
    try:
        sys.exit(main())
    except (InvalidControl, OSError, ValueError, KeyError) as error:
        print(f'invalid: {error}', file=sys.stderr)
        sys.exit(2)
