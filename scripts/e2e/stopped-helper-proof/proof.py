#!/usr/bin/env python3
import argparse
import hashlib
import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
from datetime import UTC, datetime
from pathlib import Path

CHECK = 'v-stopped-helper-bound'
TEST = 'TestAStoppedHelperHoldsTheStoreLockOnlyToItsBound'
PACKAGE = './internal/daemon'
EXACT = ['go', 'test', '-p', '2', '-count=1', '-timeout=1m', '-json', '-run', f'^{TEST}$', PACKAGE]
TIMEOUT_NS = 60 * 10**9
CUTOFF_NS = 45 * 10**9
RUNS = {'parent': 1, 'candidate': 3}
ACCOMPANYING = [
    ('accompanying-daemon', './internal/daemon',
     ['TestEveryActAsThePaneUserEndsAtItsBound', 'TestAWaitForTheStoreLockEndsAtTheActsContext']),
    ('accompanying-paneuser', './internal/paneuser',
     ['TestHostEndsAHelperAtItsOpsBound', 'TestHostReapsWhatItStartedWhereTheEndOfAHelperFails',
      'TestHostOneHeldEndsAReleasedHelperThatDoesNotExitAtItsBound']),
    ('accompanying-legion', './cmd/legion',
     ['TestTheInstalledEndEndsEveryGroupOfItsSessionAndNoOtherSession', 'TestTheRealSwitchEndsAHelperThatWillNotStop']),
]
STAMPS = {
    './internal/daemon': 'github.com/sjawhar/legion/daemon/internal/daemon.stoppedHelperRevision',
    './cmd/legion': 'github.com/sjawhar/legion/daemon/cmd/legion.installedEndTestedRevision',
}
REQUIRED = [
    'binary_timer_started', 'binary_deadline', 'cutoff', 'namespace', 'test_executable', 'first_act_host_started',
    'stopped_helper_watched', 'stopped_helper_stopped', 'first_operation_ended', 'end_process_started', 'end_started',
    'end_returned', 'end_answered', 'stopped_helper_exited', 'stopped_helper_reaped', 'first_act_host_returned',
    'first_act_answered', 'second_act_host_started', 'second_act_answered', 'namespace_at_end',
]
BEFORE_EXPIRY = ['binary_timer_started', 'binary_deadline', 'cutoff', 'namespace', 'test_executable',
                 'first_act_host_started', 'stopped_helper_watched', 'stopped_helper_stopped', 'first_operation_ended']
LOCKS = [('store_lock_taken', 1), ('store_lock_released', 1), ('store_lock_taken', 2), ('store_lock_released', 2)]
PASS_STYLES = ('list', 'getsid', 'stat')
TEST_FILE_DIRS = ('tests/census/', 'scripts/e2e/stopped-helper-proof/', 'packages/daemon/internal/paneuser/paneusertest/')
COMPARABLE = 0.8


class Refusal(Exception):
    pass


def git(worktree, *args):
    return subprocess.run(['git', '-C', str(worktree), *args], check=True, capture_output=True, text=True).stdout


def test_file(path):
    return path.endswith('_test.go') or Path(path).name in ('BUILD.bazel', 'test_parts.bzl') or path.startswith(TEST_FILE_DIRS)


def worktree_state(worktree):
    head = git(worktree, 'rev-parse', 'HEAD').strip()
    changed = sorted({line[3:].split(' -> ')[-1] for line in git(worktree, 'status', '--porcelain', '--untracked-files=all').splitlines()})
    product = [path for path in changed if not test_file(path)]
    if product:
        raise Refusal(f'the worktree at {head} differs from its revision in files that are not test code: {product}')
    return {'head': head, 'changed': changed}


def visible():
    return sum(1 for name in os.listdir('/proc') if name.isdigit())


def sample():
    with open('/proc/loadavg') as loadavg:
        load = [float(part) for part in loadavg.read().split()[:3]]
    return {'pid_namespace': os.readlink('/proc/self/ns/pid'), 'visible_processes': visible(), 'load': load,
            'mono_ns': time.monotonic_ns(), 'wall': datetime.now(UTC).isoformat(timespec='milliseconds')}


def members_of(pgid):
    count = 0
    for name in os.listdir('/proc'):
        if not name.isdigit():
            continue
        try:
            with open(f'/proc/{name}/stat') as stat:
                fields = stat.read().rsplit(')', 1)[1].split()
        except OSError:
            continue
        if fields[0] != 'Z' and int(fields[2]) == pgid:
            count += 1
    return count


IDLE = '''j=0
while [ "$j" -lt "$1" ]; do
  ( i=0; while [ "$i" -lt "$2" ]; do { read x <"$3"; } & i=$((i+1)); done; wait ) &
  j=$((j+1))
done
wait
'''


class IdleProcesses:
    def __init__(self, count, scratch, limit):
        self.count, self.scratch, self.limit = count, scratch, limit
        self.process, self.started = None, None

    def __enter__(self):
        if self.count <= 0:
            return self
        per = 500
        groups = -(-self.count // per)
        fifo = Path(self.scratch) / 'idle.fifo'
        os.mkfifo(fifo)
        baseline = visible()
        self.process = subprocess.Popen(['sh', '-c', IDLE, 'idle', str(groups), str(per), str(fifo)],
                                        stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                        start_new_session=True)
        self.started = time.monotonic()
        self.watchdog = threading.Timer(self.limit, self.kill)
        self.watchdog.start()
        want = groups * per + groups + 1
        while members_of(self.process.pid) < want:
            if time.monotonic() - self.started > 120:
                raise Refusal(f'the idle processes did not all start within 120 s: {members_of(self.process.pid)} of {want}')
            time.sleep(0.5)
        self.full = {'pgid': self.process.pid, 'members': want, 'visible_before': baseline, 'visible_full': visible()}
        return self

    def left(self):
        return None if self.started is None else self.limit - (time.monotonic() - self.started)

    def kill(self):
        try:
            os.killpg(self.process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass

    def __exit__(self, *exc):
        if self.process is None:
            return False
        self.watchdog.cancel()
        self.kill()
        self.process.wait()
        deadline = time.monotonic() + 60
        while members_of(self.process.pid) and time.monotonic() < deadline:
            time.sleep(0.5)
        self.full['left_after_kill'] = members_of(self.process.pid)
        self.full['lived_s'] = round(time.monotonic() - self.started, 1)
        return False


def run_go(worktree, label, argv, env, out):
    before = sample()
    started = time.monotonic()
    with open(out / f'{label}.json', 'w') as log, open(out / f'{label}.stderr', 'w') as stderr:
        code = subprocess.run(argv, cwd=Path(worktree) / 'packages' / 'daemon', env=env, stdout=log, stderr=stderr, check=False).returncode
    return {'label': label, 'argv': argv, 'exit': code, 'elapsed_s': round(time.monotonic() - started, 3),
            'before': before, 'after': sample(), 'log': f'{label}.json', 'stderr': f'{label}.stderr'}


def stamped(env, package, revision, **more):
    env = dict(env, **more)
    env['GOFLAGS'] = f'-ldflags=-X={STAMPS[package]}={revision}'
    return env


def run(args):
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=False)
    trees = {'parent': Path(args.parent).resolve(), 'candidate': Path(args.candidate).resolve()}
    manifest = {'check': CHECK, 'driver': 1, 'exact': EXACT, 'go': subprocess.run(['go', 'version'], capture_output=True, text=True, check=True).stdout.strip(),
                'worktrees': {role: worktree_state(tree) for role, tree in trees.items()}, 'runs': []}
    candidate = manifest['worktrees']['candidate']['head']
    legion = out / 'legion'
    subprocess.run(['go', 'build', '-buildvcs=false', '-ldflags', f'-X main.revision={candidate}', '-o', str(legion), './cmd/legion'],
                   cwd=trees['candidate'] / 'packages' / 'daemon', check=True)
    version = subprocess.run([str(legion), 'version'], capture_output=True, text=True, check=True).stdout.splitlines()[0]
    manifest['installed_command'] = {'version': version, 'revision': candidate, 'sha256': hashlib.sha256(legion.read_bytes()).hexdigest()}
    base = dict(os.environ)
    for role, tree in trees.items():
        head = manifest['worktrees'][role]['head']
        warm = ['go', 'test', '-count=1', '-run', '^$', PACKAGE]
        subprocess.run(warm, cwd=tree / 'packages' / 'daemon', env=stamped(base, PACKAGE, head), check=True, stdout=subprocess.DEVNULL)
    for label, package, _ in ACCOMPANYING:
        env = stamped(base, package, candidate) if package in STAMPS else base
        subprocess.run(['go', 'test', '-count=1', '-run', '^$', package], cwd=trees['candidate'] / 'packages' / 'daemon', env=env,
                       check=True, stdout=subprocess.DEVNULL)
    with tempfile.TemporaryDirectory() as scratch, IdleProcesses(args.idle_processes, scratch, args.busy_limit) as idle:
        manifest['idle_processes'] = getattr(idle, 'full', None)
        for role, count in RUNS.items():
            head = manifest['worktrees'][role]['head']
            for index in range(1, count + 1):
                label = role if count == 1 else f'{role}-{index}'
                if idle.left() is not None and idle.left() < 120:
                    raise Refusal(f'the idle processes have lived close to their limit of {args.busy_limit} s; {label} did not start')
                trace = out / f'{label}.trace.jsonl'
                env = stamped(base, PACKAGE, head, LEGION_TEST_STOPPED_HELPER_TRACE=str(trace))
                record = run_go(trees[role], label, EXACT, env, out)
                record.update(worktree=role, kind='stopped_helper', tests=[TEST], trace=trace.name)
                manifest['runs'].append(record)
    for label, package, tests in ACCOMPANYING:
        env = base
        if package in STAMPS:
            env = stamped(base, package, candidate)
        if package == './cmd/legion':
            env = dict(env, LEGION_TEST_INSTALLED_LEGION=str(legion), LEGION_TEST_INSTALLED_REVISION=candidate)
        argv = ['go', 'test', '-p', '2', '-count=1', '-timeout=3m', '-json', '-run', '^(' + '|'.join(tests) + ')$', package]
        record = run_go(trees['candidate'], label, argv, env, out)
        record.update(worktree='candidate', kind='accompanying', tests=tests)
        manifest['runs'].append(record)
    manifest['idle_processes'] = getattr(idle, 'full', None)
    (out / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
    legion.unlink()
    return check_and_report(out)


def read_log(path):
    events = []
    for line in Path(path).read_text().splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    return events


def terminals(events, test):
    return [event['Action'] for event in events if event.get('Test') == test and event.get('Action') in ('pass', 'fail', 'skip')]


def check_log(label, events, tests, want_pass=True):
    output = ''.join(event.get('Output', '') for event in events)
    if 'test timed out after' in output or 'panic: test timed out' in output:
        raise Refusal(f'{label}: the test binary timed out')
    if not any(event.get('Action') == 'run' and event.get('Test') for event in events):
        raise Refusal(f'{label}: an empty sample: no test ran')
    results = {}
    for test in tests:
        ends = terminals(events, test)
        if 'skip' in ends:
            raise Refusal(f'{label}: {test} was skipped')
        if not ends:
            raise Refusal(f'{label}: {test} has no result: an omitted result')
        if len(ends) != 1:
            raise Refusal(f'{label}: {test} has {len(ends)} results, want one')
        if want_pass and ends[0] != 'pass':
            raise Refusal(f'{label}: {test} ended {ends[0].upper()}, want PASS')
        results[test] = ends[0]
    return results, output


def read_trace(path):
    return [json.loads(line) for line in Path(path).read_text().splitlines() if line.strip()]


def first(trace, name):
    return next((event for event in trace if event['event'] == name), None)


def lock(trace, name, n):
    return next((event for event in trace if event['event'] == name and event.get('with', {}).get('n') == n), None)


def check_trace(label, trace, head):
    found = {name: first(trace, name) for name in REQUIRED}
    locks = {f'{name} {n}': lock(trace, name, n) for name, n in LOCKS}
    passes = [event for event in trace if event['event'] == 'proc_pass']
    missed = first(trace, 'missed_at_cutoff')
    gaps = [name for name, event in {**found, **locks}.items() if event is None]
    want_passes = 3 * len(PASS_STYLES)
    if missed is not None:
        gaps = [name for name in gaps if name in BEFORE_EXPIRY + ['second_act_host_started', 'store_lock_taken 1']]
        want_passes = len(passes)
    if gaps or len(passes) != want_passes:
        raise Refusal(f'{label}: the observer\'s events are incomplete: missing {gaps}, {len(passes)} /proc passes of {want_passes}')
    start = found['binary_timer_started']['mono_ns']
    if found['binary_deadline']['mono_ns'] - start != TIMEOUT_NS or found['cutoff']['mono_ns'] - start != CUTOFF_NS:
        raise Refusal(f'{label}: the binary timer does not run 60 s with the cutoff 45 s after its start')
    if found['test_executable']['with'].get('revision') != head:
        raise Refusal(f'{label}: the test executable says revision {found["test_executable"]["with"].get("revision")!r}, want {head}')
    expired = found['first_operation_ended']
    if expired['with'].get('bound_op') != 'workspace' or expired['with'].get('bound') != '1s':
        raise Refusal(f'{label}: the stopped helper\'s operation ended with {expired["with"]}, want the end of its 1s workspace bound')
    if not (locks['store_lock_taken 1']['mono_ns'] < expired['mono_ns'] and found['stopped_helper_stopped']['mono_ns'] < expired['mono_ns']):
        raise Refusal(f'{label}: the stopped helper did not hold the store lock, stopped, when its bound passed')
    at = lambda event: None if event is None else event['mono_ns'] - start
    taken = locks['store_lock_taken 2']
    summary = {
        'pid_namespace': found['namespace']['with']['pid_namespace'],
        'visible_processes': found['namespace']['with']['visible_processes'],
        'visible_processes_at_end': found['namespace_at_end'] and found['namespace_at_end']['with']['visible_processes'],
        'revision': head,
        'events_s': {name: round(at(event) / 1e9, 6) for name, event in sorted({**found, **locks}.items(), key=lambda item: at(item[1]) if item[1] else 0) if event},
        'stopped_helper_reaped_after_s': None,
        'expiry_to_acquisition_s': None if taken is None else round((taken['mono_ns'] - expired['mono_ns']) / 1e9, 6),
        'missed_at_cutoff': None if missed is None else missed['with'],
        'end_s': None if not (found['end_returned'] and found['end_started']) else
        round((found['end_returned']['mono_ns'] - found['end_started']['mono_ns']) / 1e9, 6),
        'proc_pass_ns': {style: sorted(event['with']['ns'] for event in passes if event['with']['style'] == style) for style in PASS_STYLES},
        'proc_pass_entries': max((event['with']['entries'] for event in passes), default=None),
        'timer_start_mono_ns': start,
    }
    if found['stopped_helper_reaped'] is not None:
        summary['stopped_helper_reaped_after_s'] = round((found['stopped_helper_reaped']['with']['unreaped_at_mono_ns'] - start) / 1e9, 6)
    cutoff = found['cutoff']['mono_ns']
    late = [name for name, event in [('the second act took the store lock', taken), ('the second act let go of it', locks['store_lock_released 2']),
                                     ('the stopped helper exited', found['stopped_helper_exited']), ('the stopped helper was reaped', found['stopped_helper_reaped'])]
            if event is None or event['mono_ns'] > cutoff]
    summary['late'] = late
    if missed is None and not late and found['stopped_helper_reaped']['mono_ns'] < found['stopped_helper_exited']['mono_ns']:
        raise Refusal(f'{label}: the stopped helper was reaped before it exited')
    if missed is None and not late and locks['store_lock_released 1']['mono_ns'] > taken['mono_ns']:
        raise Refusal(f'{label}: the second act took the store lock before the first let go of it')
    return summary


def check(directory):
    directory = Path(directory)
    manifest = json.loads((directory / 'manifest.json').read_text())
    if manifest.get('check') != CHECK:
        raise Refusal(f'the manifest is for {manifest.get("check")!r}, not {CHECK}')
    stopped = [record for record in manifest['runs'] if record['kind'] == 'stopped_helper']
    counts = {role: sum(1 for record in stopped if record['worktree'] == role) for role in RUNS}
    if counts != RUNS:
        raise Refusal(f'the wrong number of runs: {counts}, want {RUNS}')
    heads = {role: tree['head'] for role, tree in manifest['worktrees'].items()}
    if heads['parent'] == heads['candidate']:
        raise Refusal('the parent and the candidate are one revision')
    report = {'check': CHECK, 'runs': {}, 'accompanying': {}}
    for record in stopped:
        label = record['label']
        if record['argv'] != EXACT:
            raise Refusal(f'{label}: ran {record["argv"]}, not the exact command {EXACT}')
        parent = record['worktree'] == 'parent'
        results, _ = check_log(label, read_log(directory / record['log']), [TEST], want_pass=not parent)
        if not (directory / record['trace']).is_file():
            raise Refusal(f'{label}: the test wrote no trace to {record["trace"]}')
        summary = check_trace(label, read_trace(directory / record['trace']), heads[record['worktree']])
        summary.update(result=results[TEST].upper(), worktree=record['worktree'], before=record['before'], after=record['after'], elapsed_s=record['elapsed_s'])
        offset = datetime.fromisoformat(record['before']['wall']).timestamp() * 1e9 - record['before']['mono_ns']
        for name, at in (('timer_start', 0), ('cutoff', CUTOFF_NS), ('deadline', TIMEOUT_NS)):
            summary[f'{name}_wall'] = datetime.fromtimestamp((offset + summary['timer_start_mono_ns'] + at) / 1e9, UTC).isoformat(timespec='milliseconds')
        if not parent and (summary['late'] or summary['missed_at_cutoff']):
            raise Refusal(f'{label}: an otherwise good trace with {summary["late"] or "a missed event"} after the cutoff')
        if parent and results[TEST] == 'fail' and not summary['missed_at_cutoff']:
            raise Refusal(f'{label}: the parent failed with no missed event at the cutoff, so the failure shows nothing of the bound')
        report['runs'][label] = summary
    namespaces = {summary['pid_namespace'] for summary in report['runs'].values()} | {
        record[when]['pid_namespace'] for record in stopped for when in ('before', 'after')}
    if len(namespaces) != 1:
        raise Refusal(f'the runs were not in one process namespace: {sorted(namespaces)}')
    counts = [summary['visible_processes'] for summary in report['runs'].values()]
    if min(counts) < COMPARABLE * max(counts):
        raise Refusal(f'the runs saw process counts {counts}, which are not comparable')
    for record in manifest['runs']:
        if record['kind'] != 'accompanying':
            continue
        results, output = check_log(record['label'], read_log(directory / record['log']), record['tests'])
        report['accompanying'][record['label']] = results
        if './cmd/legion' in record['argv']:
            want = f'commit {heads["candidate"]}'
            if 'the installed command says "legion ' not in output or want not in output:
                raise Refusal(f'{record["label"]}: no record that the installed command is at {heads["candidate"]}')
    if sorted(report['accompanying']) != sorted(label for label, _, _ in ACCOMPANYING):
        raise Refusal(f'the accompanying runs are {sorted(report["accompanying"])}, want {sorted(label for label, _, _ in ACCOMPANYING)}')
    parent = next(summary for summary in report['runs'].values() if summary['worktree'] == 'parent')
    report['parent_control'] = 'shown: the parent missed the cutoff' if parent['missed_at_cutoff'] or parent['late'] else \
        'not shown: the parent took the store lock back before the cutoff'
    report['heads'] = heads
    report['installed_command'] = manifest.get('installed_command')
    report['idle_processes'] = manifest.get('idle_processes')
    return report


def table(report):
    lines = []
    for label, run in report['runs'].items():
        events = run['events_s']
        lines.append(f'{label}: {run["result"]} at {run["revision"][:12]}, {run["pid_namespace"]}, {run["visible_processes"]} visible processes '
                     f'({run["before"]["visible_processes"]} before, {run["after"]["visible_processes"]} after), load {run["before"]["load"][0]}-{run["after"]["load"][0]}; '
                     f'timer start {run["timer_start_wall"]}, cutoff {run["cutoff_wall"]}, deadline {run["deadline_wall"]}, expiry to acquisition {run["expiry_to_acquisition_s"]} s, '
                     f'late {run["late"]}, missed {run["missed_at_cutoff"]}')
        lines.append('  ' + ', '.join(f'{name} +{at:.3f}' for name, at in events.items()))
    lines.append(f'parent control: {report["parent_control"]}')
    for label, results in report['accompanying'].items():
        lines.append(f'{label}: ' + ', '.join(f'{test} {result.upper()}' for test, result in results.items()))
    return '\n'.join(lines)


def check_and_report(directory):
    try:
        report = check(directory)
    except Refusal as refusal:
        print(f'refused: {refusal}', file=sys.stderr)
        return 1
    (Path(directory) / 'summary.json').write_text(json.dumps(report, indent=2) + '\n')
    print(table(report))
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=f'Run or check the proof of {CHECK}: {" ".join(EXACT)} once on the parent and three times on the candidate, and the tests beside it.')
    commands = parser.add_subparsers(dest='command', required=True)
    running = commands.add_parser('run')
    running.add_argument('--parent', required=True)
    running.add_argument('--candidate', required=True)
    running.add_argument('--out', required=True)
    running.add_argument('--idle-processes', type=int, default=0)
    running.add_argument('--busy-limit', type=int, default=900)
    checking = commands.add_parser('check')
    checking.add_argument('directory')
    args = parser.parse_args(argv)
    try:
        return run(args) if args.command == 'run' else check_and_report(args.directory)
    except Refusal as refusal:
        print(f'refused: {refusal}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
