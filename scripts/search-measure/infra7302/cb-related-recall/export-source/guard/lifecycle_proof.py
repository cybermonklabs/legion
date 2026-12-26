#!/usr/bin/env python3
import dataclasses
import ast
import errno
import fcntl
import hashlib
import inspect
import http.server
import json
import os
from pathlib import Path
import resource
import select
import signal
import socketserver
import subprocess
import sys
import threading
import textwrap
import tempfile
import time

HERE = Path(__file__).resolve().parent
VOLUME = Path('/legion/scratch/tmp')
POD_LOCK = VOLUME / 'pod.lock'
PYTHON = '/usr/bin/python3'
EXPORTER_SHA = '4ec211e58b8e7368c92f3f240527bfbd799e370d3c12f5d24cc493f35ec97112'
HELPER_SHA = '86012313373d01da10d32f81b40c27ea3251234b727c2999535deccaadd54914'
BODY = b'SYNTHETIC_RESPONSE_BODY_MUST_NOT_PRINT'
PROXY_MARKER = 'SYNTHETIC_PROXY_ENV_MUST_NOT_REACH_CHILD'
DIAGNOSTIC_SENTINEL = 'SYNTHETIC_EXCEPTION_MESSAGE_AND_LOCAL_MUST_NOT_PRINT'
OWNERSHIP_CASES = (
    'pidfd-exit-before-track', 'pidfd-enoent-ended', 'pidfd-enoent-live',
    'pidfd-permission-live', 'pidfd-enoent-unknown', 'pidfd-facility-live',
    'pidfd-teardown-exit', 'pidfd-teardown-discovery-error',
)
THREAD_REJECTION_CASES = ('thread-membership-rejected', 'thread-owner-pin-rejected')
ATTRIBUTION_CASES = ('pidfd-teardown-exit', 'pidfd-teardown-discovery-error')
IDENTITY_CASES = {
    'identity-valid': ('track', 'thread', 'real'),
    'identity-pid-missing': ('track', 'thread', 'pid-missing'),
    'identity-pid-mismatch': ('track', 'thread', 'pid-mismatch'),
    'identity-tgid-missing': ('track', 'thread', 'tgid-missing'),
    'identity-tgid-zero': ('track', 'thread', 'tgid-zero'),
    'identity-tgid-negative': ('track', 'thread', 'tgid-negative'),
    'identity-status-disappeared': ('track', 'thread', 'status-disappeared'),
    'identity-nonnumeric': ('track', 'thread', 'nonnumeric'),
    'identity-owner-refusal': ('thread_owner', 'leader', 'pid-mismatch'),
    'identity-member-refusal': ('thread_owner', 'thread', 'pid-mismatch'),
    'identity-adopted-valid': ('reap_adopted', 'leader', 'real'),
    'identity-adopted-refusal': ('reap_adopted', 'leader', 'pid-mismatch'),
    'identity-thread-exit': ('track', 'thread', 'thread-exit'),
    'identity-process-exit': ('track', 'leader', 'process-exit'),
}
IDENTITY_REFUSALS = {
    'pid-missing': ('missing', 'positive'),
    'pid-mismatch': ('mismatch', 'positive'),
    'tgid-missing': ('match', 'missing'),
    'tgid-zero': ('match', 'zero'),
    'tgid-negative': ('match', 'negative'),
    'nonnumeric': ('match', 'nonnumeric'),
}
IDENTITY_DIAGNOSTIC_CONTROLS = {
    'missing': 'identity-pid-mismatch',
    'malformed': 'identity-pid-mismatch',
    'wrong-operand': 'identity-tgid-zero',
    'wrong-caller': 'identity-owner-refusal',
    'wrong-phase': 'identity-pid-mismatch',
}


def write_json(path, value):
    temporary = path.with_name(path.name + '.next')
    temporary.write_text(json.dumps(value, sort_keys=True) + '\n')
    temporary.chmod(0o600)
    temporary.replace(path)


def wait_for(predicate, seconds=5):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(0.01)
    raise AssertionError('owned synthetic event did not arrive')


def limits_record():
    return {name: list(resource.getrlimit(which)) for name, which in (
        ('as', resource.RLIMIT_AS), ('fsize', resource.RLIMIT_FSIZE), ('core', resource.RLIMIT_CORE))}


def success_pair(root, project):
    records = [
        {'record': 'issue', 'key': 'PX-1', 'status': 'done'},
        {'record': 'issue', 'key': 'PX-2', 'status': 'todo'},
        {'record': 'pair', 'closed': 'PX-1', 'survivor': 'PX-2',
         'query': 'PX-1', 'target': 'PX-2', 'direction': 'forward'},
    ]
    corpus = b''.join((json.dumps(record, sort_keys=True) + '\n').encode() for record in records)
    (root / 'corpus.jsonl').write_bytes(corpus)
    write_json(root / 'corpus.jsonl.receipt.json', {
        'schema': 1, 'project': project, 'complete': True, 'stage': 'complete', 'exit_code': 0,
        'exporter_sha256': EXPORTER_SHA, 'helper_sha256': HELPER_SHA,
        'corpus': {'published': True, 'bytes': len(corpus), 'sha256': hashlib.sha256(corpus).hexdigest()},
        'counters': {'issues_listed': 2, 'issues_read': 2, 'issues_exported': 2,
                     'done_issues_read': 1, 'pair_records': 1, 'pairs_kept': 1, 'pairs_found': 1},
        'census': {'done_issues': 1, 'pairs_kept': 1, 'forward': 1, 'reversed': 0},
    })


def linger(root, name):
    signal.signal(signal.SIGTERM, lambda *_: write_json(root / (name + '-term.json'), {'pid': os.getpid()}))
    write_json(root / (name + '-ready.json'), {'pid': os.getpid(), 'pgid': os.getpgrp()})
    while True:
        time.sleep(0.05)

def racer(root):
    write_json(root / 'racer-ready.json', {'pid': os.getpid(), 'pgid': os.getpgrp()})
    wait_for(lambda: (root / 'racer-release').exists(), seconds=20)
    return 0


def ownership_child(root):
    wait_for(lambda: (root / 'ownership-armed').exists(), seconds=10)
    child = subprocess.Popen([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_racer', str(root)],
                             stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return child.wait()


def install_ownership_fault(guard, scenario, case):
    real_open, real_size = guard.os.pidfd_open, guard.directory_size
    real_discover, real_finish = guard.OwnedRun.discover, guard.OwnedRun.finish
    real_stat = guard.process_stat
    real_children = guard.children_of
    natural_errors = []
    hidden_pid = None
    armed = False
    discovery_failed = False
    observations = []

    def open_real(pid, flags):
        try:
            return real_open(pid, flags)
        except OSError as error:
            natural_errors.append({'pid': pid, 'errno': error.errno, 'stat': real_stat(pid),
                                   'status': status_identity(pid)})
            write_json(case / 'natural-pidfd-errors.json', {'observations': natural_errors})
            raise

    def status_identity(pid):
        try:
            lines = Path('/proc', str(pid), 'status').read_text().splitlines()
        except (FileNotFoundError, ProcessLookupError):
            return None
        return {name: int(value.strip()) for line in lines
                for name, separator, value in [line.partition(':')]
                if separator and name in ('Pid', 'Tgid', 'PPid')}

    def children_of(pid):
        children = real_children(pid)
        for marker in case.glob('run.*/proxy-thread-ready.json'):
            thread = json.loads(marker.read_text())
            if thread['ppid'] == pid and real_stat(thread['tid']) is not None:
                children.add(thread['tid'])
        return children

    def measure(root):
        nonlocal armed
        if not armed:
            armed = True
            (root / 'ownership-armed').touch(mode=0o600)
            try:
                wait_for(lambda: (root / 'racer-ready.json').exists(), seconds=10)
            except AssertionError as error:
                raise RuntimeError('owned racer did not reach the arming barrier') from error
            if scenario.startswith('pidfd-teardown-'):
                (root / 'teardown-requested').touch(mode=0o600)
                private_local = DIAGNOSTIC_SENTINEL
                raise ValueError('synthetic supervisor failure after owned racer arming: ' + private_local)
        return real_size(root)

    def open_pidfd(pid, flags):
        nonlocal hidden_pid
        roots = list(case.glob('run.*/racer-ready.json'))
        if not roots:
            return open_real(pid, flags)
        marker = roots[0]
        if json.loads(marker.read_text())['pid'] != pid:
            return open_real(pid, flags)
        root = marker.parent
        before = real_stat(pid)
        if before is None or before['state'] in ('Z', 'X', 'x'):
            return open_real(pid, flags)
        if scenario in ('pidfd-enoent-live', 'pidfd-permission-live',
                        'pidfd-enoent-unknown', 'pidfd-facility-live'):
            number = (errno.EPERM if scenario == 'pidfd-permission-live' else
                      errno.ENOSYS if scenario == 'pidfd-facility-live' else errno.ENOENT)
            if scenario == 'pidfd-enoent-unknown':
                hidden_pid = pid
            observation = {'pid': pid, 'before': before, 'at_open': 'live', 'errno': number}
        else:
            (root / 'racer-release').touch(mode=0o600)
            try:
                wait_for(lambda: real_stat(pid) is None)
            except AssertionError as error:
                raise RuntimeError('owned racer was not reaped before pidfd acquisition') from error
            number = errno.ENOENT if scenario != 'pidfd-exit-before-track' else None
            observation = {'pid': pid, 'before': before, 'at_open': 'absent', 'errno': number}
            if number is None:
                try:
                    descriptor = real_open(pid, flags)
                except OSError as error:
                    observation['errno'] = error.errno
                    observations.append(observation)
                    write_json(root / 'pidfd-fault.json', {'observations': observations})
                    raise
                else:
                    os.close(descriptor)
                    raise RuntimeError('real pidfd acquisition unexpectedly succeeded after owned reaping')
        observations.append(observation)
        write_json(root / 'pidfd-fault.json', {'observations': observations})
        raise OSError(number, os.strerror(number))

    def process_stat(pid):
        current = real_stat(pid)
        if pid == hidden_pid and current is not None and current['state'] not in ('Z', 'X', 'x'):
            return None
        return current

    def discover(owned):
        nonlocal discovery_failed
        real_discover(owned)
        if scenario == 'pidfd-teardown-discovery-error' and owned.phase == 'teardown' and not discovery_failed:
            discovery_failed = True
            write_json(case / 'discovery-error-injected.json', {'pid': owned.leader})
            private_local = DIAGNOSTIC_SENTINEL
            raise RuntimeError('synthetic teardown discovery failure: ' + private_local)

    def finish(owned):
        ended = os.waitid(os.P_PID, owned.leader, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        if ended is None:
            raise RuntimeError('leader finish preceded its real exit')
        observed = ended.si_status if ended.si_code == os.CLD_EXITED else -ended.si_status
        raw = real_finish(owned)
        write_json(case / 'leader-exit-observed.json', {'returncode': observed})
        return raw

    def restore():
        guard.directory_size, guard.os.pidfd_open = real_size, real_open
        guard.OwnedRun.discover, guard.OwnedRun.finish = real_discover, real_finish
        guard.process_stat = real_stat
        guard.children_of = real_children

    guard.directory_size, guard.os.pidfd_open = measure, open_pidfd
    guard.OwnedRun.discover, guard.OwnedRun.finish = discover, finish
    guard.process_stat = process_stat
    guard.children_of = children_of
    return restore


def attribution_control(guard, mutation, case):
    tree = ast.parse(textwrap.dedent(inspect.getsource(guard.guard_exception_site)))
    loops = [node for node in tree.body[0].body if isinstance(node, ast.While)]
    branches = [node for node in loops[0].body if isinstance(node, ast.If)] if len(loops) == 1 else []
    if len(branches) != 1:
        raise ValueError('attribution control cannot identify the site selection')
    branch = branches[0]
    if mutation == 'missing-site':
        branch.test = ast.Constant(value=False)
    elif mutation == 'wrong-line':
        lines = [node for node in ast.walk(branch) if isinstance(node, ast.Attribute) and node.attr == 'tb_lineno']
        if len(lines) != 1:
            raise ValueError('attribution control cannot identify the selected line')
        line = lines[0]
        for node in ast.walk(branch):
            if isinstance(node, ast.Dict):
                for index, value in enumerate(node.values):
                    if value is line:
                        node.values[index] = ast.BinOp(left=line, op=ast.Add(), right=ast.Constant(value=1))
    else:
        raise ValueError('unknown attribution control')
    ast.fix_missing_locations(tree)
    namespace = {}
    exec(compile(tree, '<synthetic-attribution-control>', 'exec'), vars(guard), namespace)
    write_json(case / 'attribution-control.json', {'mutation': mutation, 'production_file_changed': False})
    return namespace['guard_exception_site']


def assert_attribution(case, root, name, outcome):
    import export_guard as guard
    tree = ast.parse((HERE / 'export_guard.py').read_text())
    run = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'run_attempt')
    calls = [node for node in ast.walk(run) if isinstance(node, ast.Call)
             and isinstance(node.func, ast.Name) and node.func.id == 'directory_size']
    if len(calls) != 1:
        raise AssertionError('attribution proof cannot identify the initiating guard call')
    expected = {'operation': 'directory_size', 'type': 'ValueError', 'errno': None,
                'site': {'function': 'run_attempt', 'line': calls[0].lineno}}
    observed = outcome['supervisor_error']
    captured = ((case / 'stdout.json').read_bytes() + (case / 'stderr.bin').read_bytes()
                + (root / 'guard-result.json').read_bytes() + json.dumps(outcome, sort_keys=True).encode())
    if DIAGNOSTIC_SENTINEL.encode() in captured:
        raise AssertionError('attribution-private-sentinel-leaked')
    if not isinstance(observed, dict) or set(observed) != set(expected):
        raise AssertionError('attribution-metadata-fields-differ')
    if {key: observed[key] for key in ('operation', 'type', 'errno')} != {
            key: expected[key] for key in ('operation', 'type', 'errno')}:
        raise AssertionError('attribution-initiating-operation-or-error-replaced')
    site = observed['site']
    if not isinstance(site, dict) or set(site) != {'function', 'line'}:
        raise AssertionError('attribution-site-fields-differ')
    failure = ('attribution-initiating-site-missing' if site['function'] is None or site['line'] is None else
               'attribution-initiating-site-wrong' if site != expected['site'] or type(site['line']) is not int else None)
    if name == 'pidfd-teardown-discovery-error' and not any(
            item == {'operation': 'discover', 'type': 'RuntimeError', 'errno': None, 'phase': 'teardown'}
            for item in outcome['ownership']['teardown_errors']):
        raise AssertionError('attribution-later-teardown-error-not-observed')
    write_json(case / 'attribution-check.json', {
        'expected': expected, 'observed': observed, 'specific_attribution_observed': failure is None,
        'sentinel_absent': True, 'later_teardown_error_observed': name == 'pidfd-teardown-discovery-error',
        'raw_timeout_returncode': outcome['raw_timeout_returncode'],
        'raw_exporter_returncode': outcome['raw_exporter_returncode'], 'wrapper_exit': outcome['wrapper_exit'],
        'owned_children_remaining': outcome['owned_children_remaining'],
        'lock_held_at_finalization': outcome['lock_held_at_finalization'],
        'unrelated_survived': True, 'control_failure': failure,
    })
    if failure is not None:
        raise AssertionError(failure)

    class SyntheticStat:
        def read_text(self):
            private_local = DIAGNOSTIC_SENTINEL
            return '0 (synthetic) S ' + private_local + ' 0 ' + '0 ' * 18

    real_path = guard.Path
    guard.Path = lambda *_: SyntheticStat()
    try:
        try:
            guard.process_stat(0)
        except ValueError as error:
            nested = guard.guard_exception_site(error)
        else:
            raise AssertionError('attribution nested-frame input did not raise')
    finally:
        guard.Path = real_path
    read_stat = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'read_process_stat')
    returned = next(node for node in read_stat.body if isinstance(node, ast.Return))
    if nested != {'function': 'read_process_stat', 'line': returned.lineno}:
        raise AssertionError('attribution-deepest-guard-frame-wrong')
    namespace = {}
    exec(compile('def read_process_stat():\n    private_local = ' + repr(DIAGNOSTIC_SENTINEL)
                 + '\n    raise ValueError(private_local)\n', guard.__file__, 'exec'), vars(guard), namespace)
    try:
        namespace['read_process_stat']()
    except ValueError as error:
        unknown = guard.guard_exception_site(error)
    else:
        raise AssertionError('attribution foreign-frame input did not raise')
    if unknown != {'function': None, 'line': None}:
        raise AssertionError('attribution-foreign-frame-accepted')
    if DIAGNOSTIC_SENTINEL in json.dumps({'nested': nested, 'unknown': unknown}):
        raise AssertionError('attribution-projection-private-sentinel-leaked')
    write_json(case / 'attribution-projection-check.json', {
        'deepest_guard_site': nested, 'foreign_same_filename_name_and_globals_site': unknown, 'sentinel_absent': True,
    })


def thread_rejection_bypass(guard, scenario, case):
    tree = ast.parse(textwrap.dedent(inspect.getsource(guard.OwnedRun.thread_owner)))
    branches = [node for node in tree.body[0].body if isinstance(node, ast.If)]
    if len(branches) != 2:
        raise ValueError('thread rejection control cannot identify both refusal branches')
    index = 0 if scenario == 'thread-membership-rejected' else 1
    branch = branches[index]
    if (len(branch.body) != 2 or not isinstance(branch.body[0], ast.Expr)
            or not isinstance(branch.body[0].value, ast.Call)
            or not isinstance(branch.body[0].value.func, ast.Attribute)
            or branch.body[0].value.func.attr != 'note_pending'
            or not isinstance(branch.body[1], ast.Return)):
        raise ValueError('thread rejection control does not match the production refusal shape')
    write_json(case / 'thread-rejection-control.json', {
        'scenario': scenario, 'mutation': 'bypass-membership-refusal' if index == 0 else 'bypass-owner-pin-refusal',
        'original_condition': ast.unparse(branch.test), 'production_file_changed': False,
    })
    branch.test = ast.Constant(value=False)
    ast.fix_missing_locations(tree)
    namespace = {}
    exec(compile(tree, '<synthetic-thread-rejection-control>', 'exec'), vars(guard), namespace)
    return namespace['thread_owner']


def install_thread_rejection(guard, scenario, case, bypass):
    real_open, real_read, real_children = guard.os.pidfd_open, guard.read_process_stat, guard.children_of
    real_discover, real_finish = guard.OwnedRun.discover, guard.OwnedRun.finish
    real_thread_owner = guard.OwnedRun.thread_owner
    checked_thread_owner = thread_rejection_bypass(guard, scenario, case) if bypass else real_thread_owner
    target = None
    active_owned = None
    in_thread_owner = False
    member_read_in_call = False
    observations = {'membership_reads': [], 'owner_opens': [], 'thread_owner_calls': [],
                    'owner_successful_opens': 0, 'control_bypass': bypass}

    def record():
        write_json(case / 'thread-rejection-fault.json', observations)

    def read_stat(path):
        nonlocal member_read_in_call
        current = real_read(path)
        if (scenario == 'thread-membership-rejected' and target is not None and current is not None
                and in_thread_owner and not member_read_in_call
                and path == Path('/proc', str(target['tgid']), 'task', str(target['tid']), 'stat')):
            member_read_in_call = True
            altered = {**current, 'start': current['start'] + 1}
            observations['membership_reads'].append({'real': current, 'observed': altered})
            record()
            return altered
        return current

    def open_pidfd(pid, flags):
        if target is not None and pid == target['tgid']:
            entry = {'pid': pid, 'stat': guard.process_stat(pid), 'inside_thread_owner': in_thread_owner,
                     'known_before': pid in active_owned.known if active_owned is not None else None}
            if scenario == 'thread-owner-pin-rejected':
                entry['errno'] = errno.EPERM
                observations['owner_opens'].append(entry)
                record()
                raise PermissionError(errno.EPERM, os.strerror(errno.EPERM))
            descriptor = real_open(pid, flags)
            observations['owner_successful_opens'] += 1
            entry['errno'] = None
            observations['owner_opens'].append(entry)
            record()
            return descriptor
        return real_open(pid, flags)

    def children_of(pid):
        children = real_children(pid)
        if target is not None and target['ppid'] == pid and guard.process_stat(target['tid']) is not None:
            children.add(target['tid'])
        return children

    def thread_owner(owned, tid, before, tgid):
        nonlocal in_thread_owner, member_read_in_call
        targeted = target is not None and tid == target['tid']
        entry = {'tid': tid, 'tgid': tgid, 'before': before, 'known_before': tgid in owned.known}
        if targeted:
            in_thread_owner = True
            member_read_in_call = False
        try:
            returned = (checked_thread_owner if targeted and before['state'] not in ('Z', 'X', 'x')
                        else real_thread_owner)(owned, tid, before, tgid)
        finally:
            in_thread_owner = False
        if targeted:
            entry.update(returned=returned, known_after=tgid in owned.known)
            observations['thread_owner_calls'].append(entry)
            record()
            if returned is not None:
                (Path(observations['root']) / 'thread-rejection-release').touch(mode=0o600)
        return returned

    def discover(owned):
        nonlocal target, active_owned
        active_owned = owned
        if target is None:
            try:
                marker = wait_for(lambda: next(case.glob('run.*/thread-rejection-ready.json'), None))
            except AssertionError as error:
                raise RuntimeError('thread rejection publication barrier was not reached') from error
            target = json.loads((marker.parent / 'proxy-thread-ready.json').read_text())
            observations.update(target=target, root=str(marker.parent),
                                owner_known_at_arm=target['tgid'] in owned.known)
            record()
            if scenario == 'thread-membership-rejected':
                owned.track(target['tgid'], guard.process_stat(target['tgid']))
        return real_discover(owned)

    def finish(owned):
        ended = os.waitid(os.P_PID, owned.leader, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        if ended is None:
            raise RuntimeError('thread rejection finish preceded the real leader exit')
        observed = ended.si_status if ended.si_code == os.CLD_EXITED else -ended.si_status
        raw = real_finish(owned)
        write_json(case / 'leader-exit-observed.json', {'returncode': observed})
        return raw

    def restore():
        guard.os.pidfd_open, guard.read_process_stat, guard.children_of = real_open, real_read, real_children
        guard.OwnedRun.discover, guard.OwnedRun.finish = real_discover, real_finish
        guard.OwnedRun.thread_owner = real_thread_owner

    guard.os.pidfd_open, guard.read_process_stat, guard.children_of = open_pidfd, read_stat, children_of
    guard.OwnedRun.discover, guard.OwnedRun.finish = discover, finish
    guard.OwnedRun.thread_owner = thread_owner
    return restore


def assert_thread_rejection(case, root, name, outcome, code):
    import export_guard as guard
    fault = json.loads((case / 'thread-rejection-fault.json').read_text())
    target = fault['target']
    calls = fault['thread_owner_calls']
    evidence = outcome['ownership']
    failure = ('thread-membership-rejection-bypassed' if name == 'thread-membership-rejected'
               else 'thread-owner-pin-rejection-bypassed')
    bypassed = (any(call['returned'] is not None for call in calls)
                or any(item['tid'] == target['tid'] for item in evidence['threads']))
    if not calls or target['tid'] == target['tgid'] or any(
            call['tid'] != target['tid'] or call['tgid'] != target['tgid'] for call in calls):
        raise AssertionError('thread rejection did not reach the real nonleader ownership check')
    assert_dead(target['tid'])
    rejected_thread = [item for item in evidence['unverified']
                       if item['pid'] == target['tid'] and item.get('tgid') == target['tgid']]
    rejection_missing = (not rejected_thread or outcome['guard_reason'] != 'ownership-unverified'
                         or rejected_thread[0]['classification'] != 'live-without-pidfd'
                         or rejected_thread[0]['state'] in ('Z', 'X', 'x'))
    if name == 'thread-membership-rejected':
        if (not fault['membership_reads'] or fault['owner_successful_opens'] < 1
                or not any(call['known_before'] for call in calls)
                or any(item['observed'] != {**item['real'], 'start': item['real']['start'] + 1}
                       for item in fault['membership_reads'])):
            raise AssertionError('membership rejection did not isolate the contradictory real thread start')
        if (any(item['pid'] == target['tgid'] for item in evidence['unverified'])
                or any(item['errno'] is not None for item in fault['owner_opens'])):
            raise AssertionError('membership rejection was confounded by a real owner capability failure')
    else:
        opens = fault['owner_opens']
        rejected_owner = [item for item in evidence['unverified']
                          if item['pid'] == target['tgid'] and item['errno'] == 1
                          and item['error_category'] == 'permission']
        if (not opens or not rejected_owner or fault['owner_successful_opens'] != 0
                or fault['owner_known_at_arm']
                or any(item['known_before'] is not False or item['errno'] != 1 for item in opens)
                or any(call['known_before'] or call['known_after'] for call in calls)
                or not any(item['inside_thread_owner'] for item in opens)):
            raise AssertionError('owner-pin rejection did not fail acquisition before the first pin inside thread_owner')
    observed = json.loads((case / 'leader-exit-observed.json').read_text())['returncode']
    if outcome['raw_timeout_returncode'] != observed:
        raise AssertionError('thread rejection rewrote the real leader wait status')
    expected = observed if observed >= 0 else 128 - observed
    if code != (70 if expected == 0 and outcome['qualification_errors'] else expected):
        raise AssertionError('thread rejection rewrote the real wrapper status')
    child_path = root / 'child-result.json'
    child_raw = json.loads(child_path.read_text())['raw_exporter_returncode'] if child_path.exists() else None
    if outcome['raw_exporter_returncode'] != child_raw:
        raise AssertionError('thread rejection rewrote or invented the exporter wait status')
    if json.loads((root / 'guard-result.json').read_text()) != outcome:
        raise AssertionError('thread rejection did not retain its complete final outcome')
    if not bypassed and not rejection_missing:
        if (code == 0 or outcome['synthetic_qualified'] or outcome['qualified_corpus']
                or (root / 'corpus.jsonl.receipt.json').exists()):
            raise AssertionError('thread rejection left a qualifying adjacent receipt')
        receipt = json.loads((root / 'rejected-receipt.json').read_text())
        if (receipt.get('complete') is not True or receipt.get('stage') != 'complete'
                or receipt.get('exit_code') != 0 or receipt.get('project') != name
                or receipt.get('exporter_sha256') != EXPORTER_SHA or receipt.get('helper_sha256') != HELPER_SHA
                or receipt.get('corpus') != {'published': True, **guard.file_identity(root / 'corpus.jsonl')}):
            raise AssertionError('thread rejection lost its matching complete refused receipt')
    write_json(case / 'thread-rejection-check.json', {
        'scenario': name, 'specific_rejection_observed': not bypassed and not rejection_missing, 'target': target,
        'raw_timeout_returncode': observed, 'raw_exporter_returncode': child_raw,
        'wrapper_exit': code, 'control_bypass': fault['control_bypass'],
        'bypass_detected': bypassed or rejection_missing,
        'control_failure': failure if bypassed or rejection_missing else None,
        'owned_children_remaining': outcome['owned_children_remaining'],
        'lock_held_at_finalization': outcome['lock_held_at_finalization'],
        'unrelated_survived': True,
    })
    if bypassed or rejection_missing:
        raise AssertionError(failure)


def identity_pipe_read(descriptor, expected, seconds=5):
    if not select.select([descriptor], [], [], seconds)[0] or os.read(descriptor, 1) != expected:
        raise RuntimeError('identity-pipe-barrier-failed')


def identity_wait(predicate, reason):
    try:
        return wait_for(predicate)
    except AssertionError as error:
        raise RuntimeError(reason) from error


def identity_helper(root, pipe_root):
    descriptors = {name: os.open(pipe_root / name, os.O_RDWR | os.O_NONBLOCK)
                   for name in ('thread', 'process', 'events')}
    try:
        main_limits = limits_record()

        def worker():
            tid = threading.get_native_id()
            if tid == os.getpid():
                raise RuntimeError('identity-helper-thread-not-distinct')
            write_json(root / 'identity-ready.json', {
                'pid': os.getpid(), 'tid': tid, 'limits': main_limits, 'worker_limits': limits_record(),
            })
            os.write(descriptors['events'], b'R')
            identity_pipe_read(descriptors['thread'], b'T', seconds=8)
            os.write(descriptors['events'], b'T')

        thread = threading.Thread(target=worker)
        thread.start()
        identity_pipe_read(descriptors['process'], b'P', seconds=8)
        if thread.is_alive():
            os.write(descriptors['thread'], b'T')
        thread.join(timeout=2)
        if thread.is_alive():
            raise RuntimeError('identity-helper-thread-did-not-end')
        os.write(descriptors['events'], b'P')
        return 0
    finally:
        for descriptor in descriptors.values():
            os.close(descriptor)


def identity_proxy(words):
    root = Path(words[2]).parent
    scenario = words[-1]
    pipe_root = Path(json.loads((root.parent / 'identity-pipes.json').read_text())['root'])
    bounded = words[4:]
    separator = bounded.index('--')
    command = [*bounded[:separator + 1], PYTHON, '-B', str(HERE / 'lifecycle_proof.py'),
               '_identity-helper', str(root), str(pipe_root)]
    write_json(root / 'identity-launch.json', {'launcher_pid': os.getpid(),
                                             'network_started': False, 'exporter_started': False})
    child = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                             stderr=subprocess.DEVNULL)
    wait_for(lambda: (root / 'identity-ready.json').exists())
    if IDENTITY_CASES[scenario][0] == 'reap_adopted':
        return 0
    raw = child.wait()
    return raw if raw >= 0 else 128 - raw


def identity_status_classes(text, requested, leader):
    fields = {}
    for line in text.splitlines():
        name, separator, value = line.partition(':')
        if separator and name in ('Pid', 'Tgid'):
            if name in fields:
                raise RuntimeError('identity-status-ambiguous')
            fields[name] = value.strip()
    classes, numbers = {}, {}
    for name in ('Pid', 'Tgid'):
        if name not in fields:
            classes[name] = 'missing'
            continue
        try:
            number = int(fields[name])
        except ValueError:
            classes[name] = 'nonnumeric'
        else:
            numbers[name] = number
            classes[name] = 'positive' if number > 0 else 'zero' if number == 0 else 'negative'
    defects = []
    if classes['Pid'] == 'nonnumeric' or classes['Tgid'] == 'nonnumeric':
        defects.append('nonnumeric')
    if classes['Pid'] == 'missing':
        defects.append('pid-missing')
    elif 'Pid' in numbers and numbers['Pid'] != requested:
        defects.append('pid-mismatch')
    if classes['Tgid'] in ('missing', 'zero', 'negative'):
        defects.append('tgid-' + classes['Tgid'])
    if len(defects) > 1 or numbers.get('Tgid', leader) > 0 and numbers.get('Tgid', leader) != leader:
        raise RuntimeError('identity-status-ambiguous')
    branch = defects[0] if defects else 'valid-leader' if requested == leader else 'valid-nonleader'
    return {'branch': branch, 'pid_field': classes['Pid'], 'tgid_field': classes['Tgid'],
            'requested_identity': ('missing' if classes['Pid'] == 'missing' else
                                   'nonnumeric' if classes['Pid'] == 'nonnumeric' else
                                   'match' if numbers['Pid'] == requested else 'mismatch')}


def identity_refusal_control(guard, case):
    tree = ast.parse(textwrap.dedent(inspect.getsource(guard.process_tgid)))
    branches = [node for node in tree.body[0].body if isinstance(node, ast.If)]
    if (len(branches) != 1 or len(branches[0].body) != 1
            or not isinstance(branches[0].body[0], ast.Raise)):
        raise ValueError('identity-control-refusal-shape-differs')
    branches[0].test = ast.Constant(value=False)
    ast.fix_missing_locations(tree)
    namespace = {}
    exec(compile(tree, '<synthetic-identity-refusal-control>', 'exec'), vars(guard), namespace)
    write_json(case / 'identity-control.json', {
        'mutation': 'disable-selected-process-tgid-identity-refusal', 'production_file_changed': False,
    })
    return namespace['process_tgid']


def identity_diagnostic_control(guard, mutation, case):
    name = 'identity_refusal_error' if mutation == 'wrong-operand' else 'guard_identity_refusal'
    tree = ast.parse(textwrap.dedent(inspect.getsource(getattr(guard, name))))
    function = tree.body[0]
    if mutation == 'wrong-operand':
        labels = [node for node in ast.walk(function)
                  if isinstance(node, ast.Constant) and node.value == 'zero']
        if len(labels) != 1:
            raise ValueError('identity-diagnostic-control-operand-shape-differs')
        labels[0].value = 'negative'
    else:
        returns = [node for node in function.body if isinstance(node, ast.Return)
                   and isinstance(node.value, ast.Dict)]
        if len(returns) != 1:
            raise ValueError('identity-diagnostic-control-projection-shape-differs')
        returned = returns[0]
        if mutation == 'missing':
            returned.value = ast.Constant(value=None)
        elif mutation == 'malformed':
            returned.value = ast.Dict(keys=[], values=[])
        elif mutation in ('wrong-caller', 'wrong-phase'):
            field = 'caller' if mutation == 'wrong-caller' else 'phase'
            indexes = [index for index, key in enumerate(returned.value.keys)
                       if isinstance(key, ast.Constant) and key.value == field]
            if len(indexes) != 1:
                raise ValueError('identity-diagnostic-control-field-shape-differs')
            returned.value.values[indexes[0]] = ast.Constant(
                value='OwnedRun.track' if mutation == 'wrong-caller' else 'teardown')
        else:
            raise ValueError('identity-diagnostic-control-unknown')
    ast.fix_missing_locations(tree)
    namespace = {}
    exec(compile(tree, '<synthetic-identity-diagnostic-control>', 'exec'), vars(guard), namespace)
    write_json(case / 'identity-diagnostic-control.json', {
        'mutation': mutation, 'production_file_changed': False,
    })
    setattr(guard, name, namespace[name])


def install_identity_fault(guard, scenario, case, bypass):
    caller, role, effect = IDENTITY_CASES[scenario]
    real_path, real_tgid = guard.Path, guard.process_tgid
    real_discover, real_finish = guard.OwnedRun.discover, guard.OwnedRun.finish
    real_reap, real_children = guard.OwnedRun.reap_adopted, guard.children_of
    real_stat = guard.process_stat
    checked_tgid = identity_refusal_control(guard, case) if bypass else real_tgid
    # The issue volume disables FIFO opens; only these owned barriers use tmpfs.
    pipe_root = Path(tempfile.mkdtemp(prefix='a59-identity-', dir='/tmp'))
    pipes = {}
    try:
        for name in ('thread', 'process', 'events'):
            os.mkfifo(pipe_root / name, 0o600)
            pipes[name] = os.open(pipe_root / name, os.O_RDWR | os.O_NONBLOCK)
        write_json(case / 'identity-pipes.json', {'root': str(pipe_root)})
    except BaseException:
        for descriptor in pipes.values():
            os.close(descriptor)
        for name in ('thread', 'process', 'events'):
            (pipe_root / name).unlink(missing_ok=True)
        pipe_root.rmdir()
        raise
    target = None
    owned_now = None
    reading = None
    armed = False
    selected = False
    thread_released = False
    process_released = False
    completion_observed = False
    starts = {}
    observations = {'scenario': scenario, 'control_bypass': bypass, 'reads': [], 'read_counts': {},
                    'selected_read': None, 'adopted_exit_observed': False, 'raw_adopted_returncode': None,
                    'pipe_thread_release': False, 'pipe_process_release': False}
    codes = {getattr(guard.OwnedRun, name).__code__: name
             for name in ('track', 'thread_owner', 'reap_adopted')}

    def record():
        write_json(case / 'identity-fault.json', observations)

    def observe(item):
        key = '/'.join(str(item[name]) for name in ('caller', 'role', 'source', 'branch', 'phase'))
        observations['read_counts'][key] = observations['read_counts'].get(key, 0) + 1
        if len(observations['reads']) < 64:
            observations['reads'].append(item)
        if item['selected_boundary']:
            observations['selected_read'] = item
        record()

    def release_thread():
        nonlocal thread_released
        if not thread_released:
            os.write(pipes['thread'], b'T')
            identity_pipe_read(pipes['events'], b'T')
            thread_released = True
            observations['pipe_thread_release'] = True
            record()

    def release_process():
        nonlocal thread_released, process_released
        if not process_released:
            os.write(pipes['process'], b'P')
            if not thread_released:
                identity_pipe_read(pipes['events'], b'T')
                thread_released = True
            identity_pipe_read(pipes['events'], b'P')
            process_released = True
            observations.update(pipe_thread_release=True, pipe_process_release=True)
            record()

    class IdentityPath(type(Path())):
        def read_text(self, *args, **kwargs):
            nonlocal selected
            if reading is None or self != real_path('/proc', str(reading[1]), 'status'):
                return real_path.read_text(self, *args, **kwargs)
            current_caller, requested, current_role = reading
            boundary = not selected and (current_caller, current_role) == (caller, role)
            source = 'real'
            if boundary:
                selected = True
                if effect == 'thread-exit':
                    release_thread()
                    source = 'natural-exit'
                elif effect == 'process-exit':
                    release_process()
                    source = 'natural-exit'
                elif effect != 'real':
                    current = real_stat(requested)
                    if current is None or current['start'] != starts[requested]:
                        raise RuntimeError('identity-selected-start-no-longer-matches')
                    source = 'injected-status'
            item = {'caller': 'OwnedRun.' + current_caller, 'role': current_role, 'source': source,
                    'phase': owned_now.phase, 'selected_boundary': boundary}
            try:
                text = real_path.read_text(self, *args, **kwargs)
                if boundary and effect not in ('real', 'thread-exit', 'process-exit'):
                    baseline = identity_status_classes(text, requested, target['pid'])
                    if baseline['branch'] != ('valid-leader' if current_role == 'leader' else 'valid-nonleader'):
                        raise RuntimeError('identity-injection-target-not-consistent')
                    if effect == 'status-disappeared':
                        raise FileNotFoundError(errno.ENOENT, 'synthetic-owned-status-disappearance')
                    changed = []
                    for line in text.splitlines():
                        name = line.partition(':')[0]
                        if (name, effect) in (('Pid', 'pid-missing'), ('Tgid', 'tgid-missing')):
                            continue
                        replacement = (str(requested + 1) if name == 'Pid' and effect == 'pid-mismatch' else
                                       '0' if name == 'Tgid' and effect == 'tgid-zero' else
                                       '-1' if name == 'Tgid' and effect == 'tgid-negative' else
                                       'not-an-integer' if name == 'Tgid' and effect == 'nonnumeric' else None)
                        changed.append(line if replacement is None else name + ':\t' + replacement)
                    text = '\n'.join(changed) + '\n'
            except (FileNotFoundError, ProcessLookupError):
                observe({**item, 'branch': 'status-disappeared', 'pid_field': 'missing',
                         'tgid_field': 'missing', 'requested_identity': 'missing'})
                raise
            observe({**item, **identity_status_classes(text, requested, target['pid'])})
            return text

    def process_tgid(pid):
        nonlocal reading
        if target is None or pid not in (target['pid'], target['tid']):
            return real_tgid(pid)
        current_caller = codes.get(sys._getframe(1).f_code)
        if current_caller is None:
            raise RuntimeError('identity-status-caller-ambiguous')
        current_role = 'leader' if pid == target['pid'] else 'thread'
        previous = reading
        reading = (current_caller, pid, current_role)
        try:
            function = (checked_tgid if bypass and not selected
                        and (current_caller, current_role) == (caller, role) else real_tgid)
            return function(pid)
        finally:
            reading = previous

    def children_of(pid):
        children = real_children(pid)
        if target is not None:
            current = real_stat(target['tid'])
            if current is not None and current['ppid'] == pid:
                children.add(target['tid'])
        return children

    def snapshot(owned):
        if target is None:
            return
        wanted = target['pid'] if role == 'leader' else target['tid']
        observations['selected_pending'] = [
            entry['classification'] for pid, entry in owned.pending.items() if pid == wanted]
        observations['selected_unverified'] = [
            entry['classification'] for entry in owned.unverified.values() if entry['pid'] == wanted]
        observations['selected_ended'] = [
            entry['classification'] for entry in owned.ended.values() if entry['pid'] == wanted]
        observations['thread_membership_verified'] = any(
            entry['tid'] == target['tid'] and entry['tgid'] == target['pid']
            for entry in owned.threads.values())
        record()

    def discover(owned):
        nonlocal target, owned_now, armed, completion_observed
        owned_now = owned
        if not armed:
            armed = True
            marker = identity_wait(lambda: next(case.glob('run.*/identity-ready.json'), None),
                                   'identity-helper-ready-boundary-not-reached')
            target = json.loads(marker.read_text())
            identity_pipe_read(pipes['events'], b'R')
            if caller == 'reap_adopted':
                identity_wait(lambda: owned.raw_exit() is not None, 'identity-launcher-exit-not-observed')
                identity_wait(lambda: (real_stat(target['pid']) or {}).get('ppid') == os.getpid(),
                              'identity-helper-not-adopted')
            leader, member = real_stat(target['pid']), real_stat(target['tid'])
            member_path = real_path('/proc', str(target['pid']), 'task', str(target['tid']), 'stat')
            membership = guard.read_process_stat(member_path)
            if (target['pid'] == target['tid'] or leader is None or member is None or membership is None
                    or any(membership[key] != member[key] for key in ('ppid', 'pgid', 'start'))
                    or leader['state'] in ('Z', 'X', 'x') or member['state'] in ('Z', 'X', 'x')):
                raise RuntimeError('identity-owned-ready-boundary-invalid')
            starts.update({target['pid']: leader['start'], target['tid']: member['start']})
            observations.update(ready_identity_distinct=True, real_membership_start_matched=True)
            record()
        try:
            real_discover(owned)
            if owned.phase == 'supervision' and not completion_observed:
                release_process()
                if caller == 'reap_adopted':
                    identity_wait(lambda: (real_stat(target['pid']) or {}).get('state') in ('Z', 'X', 'x'),
                                  'identity-adopted-helper-exit-not-observed')
                else:
                    identity_wait(lambda: owned.raw_exit() is not None, 'identity-leader-exit-not-observed')
                real_discover(owned)
                completion_observed = True
        finally:
            snapshot(owned)

    def reap_adopted(owned, pid, current):
        if (target is not None and pid == target['pid'] and current is not None
                and current['ppid'] == os.getpid() and current['state'] in ('Z', 'X', 'x')):
            ended = os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            if ended is None:
                raise RuntimeError('identity-adopted-exit-not-observed')
            observations['raw_adopted_returncode'] = (
                ended.si_status if ended.si_code == os.CLD_EXITED else -ended.si_status)
            record()
        reaped = real_reap(owned, pid, current)
        if target is not None and pid == target['pid'] and reaped:
            observations['adopted_exit_observed'] = True
            record()
        return reaped

    def finish(owned):
        ended = os.waitid(os.P_PID, owned.leader, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        if ended is None or owned.process.returncode is not None:
            raise RuntimeError('identity-leader-not-reserved-through-drain')
        raw = ended.si_status if ended.si_code == os.CLD_EXITED else -ended.si_status
        returned = real_finish(owned)
        write_json(case / 'leader-exit-observed.json', {'returncode': raw})
        return returned

    def restore():
        guard.Path, guard.process_tgid = real_path, real_tgid
        guard.OwnedRun.discover, guard.OwnedRun.finish = real_discover, real_finish
        guard.OwnedRun.reap_adopted, guard.children_of = real_reap, real_children
        for name, descriptor in pipes.items():
            os.close(descriptor)
            (pipe_root / name).unlink()
        pipe_root.rmdir()

    guard.Path, guard.process_tgid = IdentityPath, process_tgid
    guard.OwnedRun.discover, guard.OwnedRun.finish = discover, finish
    guard.OwnedRun.reap_adopted, guard.children_of = reap_adopted, children_of
    return restore


def assert_identity(case, outcome, code, unrelated, output, sources):
    import export_guard as guard
    scenario = case.name
    caller, role, effect = IDENTITY_CASES[scenario]
    if not outcome['started'] or outcome['root'] is None:
        raise AssertionError('identity-attempt-not-started')
    root = Path(outcome['root'])
    fault = json.loads((case / 'identity-fault.json').read_text())
    target = json.loads((root / 'identity-ready.json').read_text())
    launch = json.loads((root / 'identity-launch.json').read_text())
    if (outcome['owned_children_remaining'] != 0 or not outcome['lock_held_at_finalization']
            or outcome['ownership']['pending'] or outcome['ownership']['discovery_errors']
            or outcome['ownership']['teardown_errors']):
        raise AssertionError('identity-drain-or-lock-finalization-failed')
    with (case / 'attempt.lock').open('a+b') as probe:
        fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
    for pid in (target['pid'], target['tid'], launch['launcher_pid']):
        assert_dead(pid)
    expected_limits = {'as': [1073741824, 1073741824],
                       'fsize': [2147483648, 2147483648], 'core': [0, 0]}
    if list(root.glob('core')) or list(root.glob('core.*')):
        raise AssertionError('identity-zero-core-limit-left-a-core-file')
    if (target['limits'] != expected_limits or target['worker_limits'] != expected_limits
            or launch['network_started'] or launch['exporter_started']):
        raise AssertionError('identity-helper-envelope-or-route-differs')
    if any((root / name).exists() for name in (
            'corpus.jsonl', 'corpus.jsonl.receipt.json', 'rejected-receipt.json', 'child-result.json',
            'd.sock', 'transport.json', 'proxy-start.json')):
        raise AssertionError('identity-fixture-started-transport-or-corpus')
    observed_raw = json.loads((case / 'leader-exit-observed.json').read_text())['returncode']
    expected_code = observed_raw if observed_raw >= 0 else 128 - observed_raw
    if expected_code == 0 and outcome['qualification_errors']:
        expected_code = 70
    if (outcome['raw_timeout_returncode'] != observed_raw or outcome['raw_exporter_returncode'] is not None
            or code != expected_code or outcome['wrapper_exit'] != code
            or outcome['qualified_corpus'] or outcome['synthetic_qualified']
            or json.loads((root / 'guard-result.json').read_text()) != outcome):
        raise AssertionError('identity-raw-status-or-refusal-finalization-differs')
    if unrelated.poll() is not None or (output / 'unrelated-term.json').exists():
        raise AssertionError('identity-unrelated-process-did-not-survive')
    launch_sources = json.loads((root / 'launch.json').read_text())['sources']
    if guard.source_identities() != sources or launch_sources != sources:
        raise AssertionError('identity-source-identities-changed')
    selected = fault['selected_read']
    if (not fault.get('ready_identity_distinct') or not fault.get('real_membership_start_matched')
            or selected is None or selected['caller'] != 'OwnedRun.' + caller or selected['role'] != role):
        raise AssertionError('identity-selected-owned-boundary-not-exercised')
    expected_branch = ('valid-leader' if role == 'leader' else 'valid-nonleader') if effect == 'real' else effect
    natural = effect in ('thread-exit', 'process-exit')
    if not natural and selected['branch'] != expected_branch:
        raise AssertionError('identity-selected-branch-differs')
    expected_source = 'natural-exit' if natural else 'real' if effect == 'real' else 'injected-status'
    if selected['source'] != expected_source:
        raise AssertionError('identity-selected-read-source-differs')
    tree = ast.parse((HERE / 'export_guard.py').read_text())
    function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'process_tgid')
    refusal = next(node for node in function.body if isinstance(node, ast.If))
    refusal_line = next(node.lineno for node in refusal.body if isinstance(node, ast.Raise))
    parse_loop = next(node for node in function.body if isinstance(node, ast.For))
    parse_try = next(node for node in ast.walk(parse_loop) if isinstance(node, ast.Try))
    numeric_line = next(node.lineno for node in ast.walk(parse_try.body[0])
                        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == 'int')
    branch = selected['branch']
    error = outcome['supervisor_error']
    expected_error = {'operation': 'OwnedRun.discover', 'type': 'ValueError', 'errno': None,
                      'site': {'function': 'process_tgid',
                               'line': numeric_line if branch == 'nonnumeric' else refusal_line}}
    identity_safe = True
    diagnostic_failure = None
    expected_diagnostic = None
    observed_diagnostic = error.get('identity_refusal') if isinstance(error, dict) else None
    if branch in IDENTITY_REFUSALS:
        base_error = ({key: value for key, value in error.items() if key != 'identity_refusal'}
                      if isinstance(error, dict) else error)
        identity_safe = outcome['guard_reason'] == 'supervisor-error' and base_error == expected_error
        pid_class, tgid_class = IDENTITY_REFUSALS[branch]
        expected_diagnostic = {'pid_class': pid_class, 'tgid_class': tgid_class,
                               'caller': 'OwnedRun.' + caller, 'phase': 'supervision'}
        if selected['phase'] != expected_diagnostic['phase']:
            raise AssertionError('identity-selected-phase-differs')
        if observed_diagnostic is None:
            diagnostic_failure = 'identity-diagnostic-missing'
        elif not isinstance(observed_diagnostic, dict) or set(observed_diagnostic) != set(expected_diagnostic):
            diagnostic_failure = 'identity-diagnostic-fields-differ'
        elif any(observed_diagnostic[key] != expected_diagnostic[key] for key in ('pid_class', 'tgid_class')):
            diagnostic_failure = 'identity-diagnostic-operand-wrong'
        elif observed_diagnostic['caller'] != expected_diagnostic['caller']:
            diagnostic_failure = 'identity-diagnostic-caller-wrong'
        elif observed_diagnostic['phase'] != expected_diagnostic['phase']:
            diagnostic_failure = 'identity-diagnostic-phase-wrong'
    elif effect == 'status-disappeared':
        identity_safe = (outcome['guard_reason'] == 'ownership-unverified' and error is None
                         and 'live-without-pidfd' in fault['selected_unverified'])
    elif (error is not None or outcome['guard_reason'] not in (None, 'ownership-unverified')
            or outcome['guard_reason'] == 'ownership-unverified' and not outcome['ownership']['unverified']):
        raise AssertionError('identity-natural-or-valid-read-unexpected-failure')
    if effect == 'real':
        required = {('OwnedRun.track', 'leader', 'valid-leader'),
                    ('OwnedRun.track', 'thread', 'valid-nonleader'),
                    ('OwnedRun.thread_owner', 'leader', 'valid-leader'),
                    ('OwnedRun.thread_owner', 'thread', 'valid-nonleader')}
        seen = {(item['caller'], item['role'], item['branch']) for item in fault['reads']}
        if (not required <= seen or not fault['thread_membership_verified'] or outcome['ownership']['unverified']
                or outcome['guard_reason'] is not None or error is not None):
            raise AssertionError('identity-real-leader-or-thread-membership-not-verified')
    if caller == 'reap_adopted' and (
            not fault['adopted_exit_observed'] or fault['raw_adopted_returncode'] != 0
            or outcome['ownership']['adopted_reaped'] < 1):
        raise AssertionError('identity-real-adopted-exit-not-verified')
    if natural and (not fault['pipe_thread_release'] or not fault['pipe_process_release']):
        raise AssertionError('identity-natural-exit-pipe-boundary-not-released')
    captured = ((case / 'stdout.json').read_bytes() + (case / 'stderr.bin').read_bytes()
                + (root / 'guard-result.json').read_bytes())
    if (BODY in captured or PROXY_MARKER.encode() in captured or DIAGNOSTIC_SENTINEL.encode() in captured
            or b'not-an-integer' in captured):
        raise AssertionError('identity-private-sentinel-leaked')
    failure = 'identity-refusal-bypassed' if not identity_safe else diagnostic_failure
    check = {'scenario': scenario, 'selected_read': selected, 'identity_safety_observed': identity_safe,
             'identity_diagnostic_observed': (identity_safe and diagnostic_failure is None
                                              if branch in IDENTITY_REFUSALS else None),
             'expected_identity_refusal': expected_diagnostic, 'observed_identity_refusal': observed_diagnostic,
             'source_identities': sources, 'control_failure': failure,
             'raw_timeout_returncode': observed_raw, 'raw_exporter_returncode': None, 'wrapper_exit': code,
             'owned_children_remaining': 0, 'lock_held_at_finalization': True, 'unrelated_survived': True,
             'natural_exit_observation': natural,
             'natural_inconsistency_observed': natural and branch in IDENTITY_REFUSALS,
             'original_attempt_cause': 'inconclusive',
             'pending': fault['selected_pending'], 'unverified': fault['selected_unverified'],
             'verified_ended': fault['selected_ended']}
    write_json(case / 'identity-check.json', check)
    if failure is not None:
        raise AssertionError(failure)
    if scenario == 'identity-valid':
        class SyntheticStatus:
            def read_text(self):
                return 'Pid:\t0\nTgid:\t0\n'

        class ProjectionRun:
            phase = 'supervision'

        real_path = guard.Path
        guard.Path = lambda *_: SyntheticStatus()
        try:
            try:
                guard.process_tgid(0)
            except ValueError as error:
                unknown = guard.guard_identity_refusal(error, ProjectionRun())
                error.identity_operands = ('match',)
                malformed = guard.guard_identity_refusal(error, ProjectionRun())
            else:
                raise AssertionError('identity-projection-input-did-not-refuse')
        finally:
            guard.Path = real_path
        if unknown != {'pid_class': 'match', 'tgid_class': 'zero',
                       'caller': 'unknown', 'phase': 'supervision'}:
            raise AssertionError('identity-projection-unknown-caller-forged')
        if malformed is not None:
            raise AssertionError('identity-projection-malformed-operands-accepted')
        write_json(case / 'identity-projection-check.json', {
            'unknown_caller_refusal': unknown, 'malformed_operands_refusal': malformed,
        })


def synthetic_child(project, output):
    root = Path(output).parent
    write_json(root / 'exporter-ready.json', {'pid': os.getpid(), 'pgid': os.getpgrp()})
    write_json(root / 'limits.json', limits_record())
    checked = subprocess.run([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_limits', str(root / 'descendant-limits.json')],
                             stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if checked.returncode:
        return 91
    clean = (PROXY_MARKER not in os.environ and 'DISPATCH_TOKEN_BROKER' not in os.environ
             and 'BASH_ENV' not in os.environ and os.environ.get('DISPATCH_URL') == 'http://dispatch'
             and Path(os.environ['DISPATCH_TOKEN_FILE']).read_bytes() == b'not-a-dispatch-credential\n')
    response = subprocess.run(['/usr/bin/curl', '--silent', '--show-error', '--fail', 'http://dispatch/api/v1/synthetic'],
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    write_json(root / 'transport.json', {'environment_clean': clean, 'curl_exit': response.returncode,
                                       'local_body_matches': response.stdout == BODY})
    if not clean or response.returncode or response.stdout != BODY:
        return 92
    success_pair(root, project)
    if project in OWNERSHIP_CASES:
        return ownership_child(root)
    if project in THREAD_REJECTION_CASES:
        write_json(root / 'thread-rejection-ready.json', {'pid': os.getpid()})
        wait_for(lambda: (root / 'thread-rejection-release').exists(), seconds=20)
        return 0
    if project == 'normal':
        return 0
    if project == 'child-failure':
        return 23
    if project == 'memory-limit':
        try:
            bytearray(resource.getrlimit(resource.RLIMIT_AS)[0] + 64 * 1024 * 1024)
        except MemoryError:
            return 73
        return 93
    if project == 'file-limit':
        signal.signal(signal.SIGXFSZ, signal.SIG_DFL)
        with (root / 'oversized-file').open('wb', buffering=0) as stream:
            block = b'x' * 32768
            while True:
                stream.write(block)
    if project == 'core-limit':
        os.abort()
    if project == 'orphan-descendant':
        child = subprocess.Popen([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_linger', str(root), 'detached'],
                                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                 start_new_session=True)
        wait_for(lambda: (root / 'detached-ready.json').exists())
        write_json(root / 'detached-pid.json', {'pid': child.pid})
        return 0
    if project == 'directory-exit-success':
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        (root / 'directory-payload').write_bytes(b'x' * (1024 * 1024))
        return 0
    if project in ('directory-crossing', 'directory-raced-success', 'wall-term', 'wall-kill'):
        child = subprocess.Popen([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_linger', str(root), 'group-child'],
                                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        wait_for(lambda: (root / 'group-child-ready.json').exists())
        write_json(root / 'group-child-pid.json', {'pid': child.pid})
        if project.startswith('directory-'):
            (root / 'directory-payload').write_bytes(b'x' * (1024 * 1024))
        if project in ('directory-raced-success', 'wall-term'):
            def raced_success(*_):
                signal.signal(signal.SIGTERM, signal.SIG_IGN)
                success_pair(root, project)
                write_json(root / 'raced-success.json', {'exporter_exit': 0})
                raise SystemExit(0)
            signal.signal(signal.SIGTERM, raced_success)
        else:
            signal.signal(signal.SIGTERM, signal.SIG_IGN)
        write_json(root / 'scenario-ready.json', {'pid': os.getpid()})
        while True:
            time.sleep(0.05)
    return 94


class SyntheticServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


class SyntheticHandler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != '/api/v1/synthetic':
            self.send_error(404)
            return
        self.server.requests += 1
        self.send_response(200)
        self.send_header('Content-Length', str(len(BODY)))
        self.end_headers()
        self.wfile.write(BODY)

    def log_message(self, *_):
        pass


def synthetic_proxy(words):
    if len(words) < 5 or words[:2] != ['proxy', '--socket'] or words[3] != '--':
        return 95
    if words[-1] in IDENTITY_CASES:
        return identity_proxy(words)
    socket_path = Path(words[2])
    server = SyntheticServer(str(socket_path), SyntheticHandler)
    server.requests = 0
    socket_path.chmod(0o600)
    thread = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': 0.02}, daemon=True)
    thread.start()
    child = None

    def forward(number, _frame):
        if child is not None:
            try:
                child.send_signal(number)
            except ProcessLookupError:
                pass

    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(number, forward)
    try:
        write_json(socket_path.parent / 'proxy-start.json', {
            'pid': os.getpid(), 'pgid': os.getpgrp(), 'limits': limits_record(),
            'proxy_environment_present': PROXY_MARKER in os.environ,
        })
        if words[-1] in OWNERSHIP_CASES + THREAD_REJECTION_CASES:
            write_json(socket_path.parent / 'proxy-thread-ready.json', {
                'tid': thread.native_id, 'tgid': os.getpid(), 'ppid': os.getppid(), 'pgid': os.getpgrp(),
            })
            if thread.native_id == os.getpid():
                raise RuntimeError('proxy server thread did not receive a distinct native tid')
        child = subprocess.Popen(words[4:], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        raw = child.wait()
        write_json(socket_path.parent / 'proxy-exit.json', {'raw_child_returncode': raw, 'local_requests': server.requests})
        return raw if raw >= 0 else 128 - raw
    finally:
        server.shutdown()
        server.server_close()
        thread.join()
        socket_path.unlink(missing_ok=True)


def synthetic_attempt(spec_path):
    import export_guard as guard
    spec = json.loads(Path(spec_path).read_text())
    case = Path(spec_path).parent
    envelope = dataclasses.replace(guard.PRODUCTION, **spec.get('limits', {}))

    def admission():
        with (case / 'attempt.lock').open('a+b') as probe:
            try:
                fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                pass
            else:
                raise AssertionError('admission ran without the attempt lock')
        supplied = json.loads((case / 'available.json').read_text())
        supplied['lock_exclusive_when_probed'] = True
        write_json(case / 'admission-probe.json', supplied)
        return supplied
    originals = None
    if spec['scenario'] in OWNERSHIP_CASES:
        originals = install_ownership_fault(guard, spec['scenario'], case)
    elif spec['scenario'] in THREAD_REJECTION_CASES:
        originals = install_thread_rejection(guard, spec['scenario'], case, spec.get('thread_rejection_bypass', False))
    elif spec['scenario'] in IDENTITY_CASES:
        originals = install_identity_fault(guard, spec['scenario'], case, spec.get('identity_refusal_bypass', False))
    real_site = guard.guard_exception_site
    if spec.get('attribution_control') is not None:
        guard.guard_exception_site = attribution_control(guard, spec['attribution_control'], case)
    real_refusal_error, real_identity_projection = guard.identity_refusal_error, guard.guard_identity_refusal
    if spec.get('identity_diagnostic_control') is not None:
        identity_diagnostic_control(guard, spec['identity_diagnostic_control'], case)

    try:
        code, outcome = guard.run_attempt(
            mode='synthetic', envelope=envelope, root_parent=case, lock_path=case / 'attempt.lock',
            proxy_prefix=[PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_proxy'],
            exporter=HERE / 'synthetic-exporter.sh', project=spec['scenario'], admission_probe=admission)
    finally:
        guard.guard_exception_site = real_site
        guard.identity_refusal_error, guard.guard_identity_refusal = real_refusal_error, real_identity_projection
        if originals is not None:
            originals()
    print(json.dumps(outcome, sort_keys=True))
    return code


def assert_dead(pid):
    if Path('/proc', str(pid)).exists():
        raise AssertionError('owned descendant remains after lock release')


def proof(output, selection=None, bypass=None, site_control=None, identity_control=False, diagnostic_control=None):
    import export_guard as guard
    with POD_LOCK.open('a+b') as lock_probe:
        try:
            fcntl.flock(lock_probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            raise ValueError('run this proof under the existing pod.lock')
    output = output.absolute()
    if output.parent != VOLUME or output.exists():
        raise ValueError('output must be a new immediate child of the issue volume')
    output.mkdir(mode=0o700)
    before = guard.source_identities()
    results = []
    active = None
    unrelated = None
    good_available = {'memory_free_bytes': 8589934592, 'disk_free_bytes': 16106127360,
                      'memory_basis': 'synthetic fixture; not a pod measurement'}
    cases = [
        ('normal', {}, None),
        ('child-failure', {}, None),
        ('directory-crossing', {'directory_bytes': 524288, 'kill_seconds': 0.3}, None),
        ('directory-raced-success', {'directory_bytes': 524288, 'kill_seconds': 1.0}, None),
        ('directory-exit-success', {'directory_bytes': 524288}, None),
        ('wall-term', {'wall_seconds': 3.0, 'kill_seconds': 0.5}, None),
        ('wall-kill', {'wall_seconds': 3.0, 'kill_seconds': 0.5}, None),
        ('memory-limit', {'as_bytes': 134217728}, None),
        ('file-limit', {'file_bytes': 65536}, None),
        ('core-limit', {}, None),
        ('orphan-descendant', {'kill_seconds': 1.0}, None),
        ('admission-memory', {}, {'memory_free_bytes': 8589934591}),
        ('admission-disk', {}, {'disk_free_bytes': 16106127359}),
    ]
    cases.extend((name, {}, None) for name in OWNERSHIP_CASES)
    if selection is not None:
        cases.extend((name, {}, None) for name in THREAD_REJECTION_CASES if name in selection)
        cases.extend((name, {}, None) for name in IDENTITY_CASES if name in selection)
    if selection is not None:
        cases = [case for case in cases if case[0] in selection]
    try:
        unrelated = subprocess.Popen([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_linger', str(output), 'unrelated'],
                                     stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                     start_new_session=True)
        wait_for(lambda: (output / 'unrelated-ready.json').exists())
        wrong_command = [PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '--not-a-mode']
        wrong = subprocess.run(wrong_command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                               stderr=subprocess.PIPE, timeout=5)
        write_json(output / 'wrong-input.json', {'argv': wrong_command, 'observed_exit': wrong.returncode,
                                               'stdout_bytes': len(wrong.stdout), 'stderr_bytes': len(wrong.stderr)})
        if wrong.returncode != 2 or wrong.stdout or not wrong.stderr.startswith(b'usage:'):
            raise AssertionError('wrong input did not refuse before starting a proof')
        rendered = subprocess.run([PYTHON, '-B', str(HERE / 'export_guard.py'), 'render'],
                                  stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, timeout=5)
        rendering = json.loads(rendered.stdout)
        if rendered.returncode or rendered.stderr or not rendering['starts_nothing']:
            raise AssertionError('manifest-only command did not render without starting work')
        if rendering['timeout_argv'][:4] != ['/usr/bin/timeout', '--signal=TERM', '--kill-after=5s', '10800s']:
            raise AssertionError('production rendering changed the external safety wall')
        if Path(rendering['root']).exists() or list(output.glob('*/run.*')):
            raise AssertionError('manifest-only command created an attempt')
        write_json(output / 'production-render.json', rendering)
        ordinary_override = [PYTHON, '-B', str(HERE / 'export_guard.py'), 'run',
                             '--authorized-live-attempt', '--wall-seconds', '1']
        refused = subprocess.run(ordinary_override, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                 stderr=subprocess.PIPE, timeout=5)
        if refused.returncode != 2 or refused.stdout:
            raise AssertionError('ordinary launch accepted a production threshold override')
        write_json(output / 'production-override-refusal.json',
                   {'argv': ordinary_override, 'observed_exit': refused.returncode})
        for name, limits, unavailable in cases:
            case = output / name
            case.mkdir(mode=0o700)
            available = dict(good_available)
            available.update(unavailable or {})
            write_json(case / 'available.json', available)
            write_json(case / 'spec.json', {'scenario': name, 'limits': {'wall_seconds': 8.0, 'kill_seconds': 0.3, **limits}})
            if name in THREAD_REJECTION_CASES and bypass is not None:
                write_json(case / 'spec.json', {
                    'scenario': name, 'limits': {'wall_seconds': 8.0, 'kill_seconds': 0.3, **limits},
                    'thread_rejection_bypass': True,
                })
            if name in ATTRIBUTION_CASES and site_control is not None:
                write_json(case / 'spec.json', {
                    'scenario': name, 'limits': {'wall_seconds': 8.0, 'kill_seconds': 0.3, **limits},
                    'attribution_control': site_control,
                })
            if name in IDENTITY_CASES and identity_control:
                write_json(case / 'spec.json', {
                    'scenario': name, 'limits': {'wall_seconds': 8.0, 'kill_seconds': 0.3, **limits},
                    'identity_refusal_bypass': True,
                })
            if name in IDENTITY_CASES and diagnostic_control is not None:
                write_json(case / 'spec.json', {
                    'scenario': name, 'limits': {'wall_seconds': 8.0, 'kill_seconds': 0.3, **limits},
                    'identity_diagnostic_control': diagnostic_control,
                })
            environment = {'PATH': '/usr/bin:/bin', 'LANG': 'C.UTF-8', 'LC_ALL': 'C.UTF-8',
                           'PYTHONDONTWRITEBYTECODE': '1', PROXY_MARKER: 'present'}
            command = [PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_attempt', str(case / 'spec.json')]
            with (case / 'stdout.json').open('wb') as stdout, (case / 'stderr.bin').open('wb') as stderr:
                active = subprocess.Popen(command, env=environment, stdin=subprocess.DEVNULL, stdout=stdout, stderr=stderr)
                if name == 'orphan-descendant':
                    root = wait_for(lambda: next(case.glob('run.*/detached-term.json'), None)).parent
                    pid = json.loads((root / 'detached-ready.json').read_text())['pid']
                    if not Path('/proc', str(pid)).exists():
                        raise AssertionError('detached child ended before lock-held observation')
                    with (case / 'attempt.lock').open('a+b') as probe:
                        try:
                            fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        except BlockingIOError:
                            pass
                        else:
                            raise AssertionError('lock released while detached child remains')
                try:
                    code = active.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    active.send_signal(signal.SIGTERM)
                    active.wait(timeout=8)
                    raise AssertionError('synthetic attempt exceeded its proof deadline')
                active = None
            outcome = json.loads((case / 'stdout.json').read_text())
            if code != outcome['wrapper_exit']:
                raise AssertionError('reported wrapper exit differs from observed exit')
            if outcome['admission'].get('lock_exclusive_when_probed') is not True:
                raise AssertionError('post-lock admission was not observed')
            if name in IDENTITY_CASES:
                assert_identity(case, outcome, code, unrelated, output, before)
                results.append({'name': name, 'observed_exit': code, 'outcome': outcome, 'status': 'pass'})
                continue
            if unavailable:
                expected_reason = 'admission-memory' if name == 'admission-memory' else 'admission-disk'
                if code != 75 or outcome['started'] or outcome['root'] is not None or outcome['guard_reason'] != expected_reason:
                    raise AssertionError('admission refusal started an attempt or lost its reason')
                if list(case.glob('run.*')):
                    raise AssertionError('admission refusal created a private run directory')
            else:
                if not outcome['started'] or outcome['root'] is None:
                    raise AssertionError('synthetic attempt did not start: ' + str(outcome['guard_reason']))
                root = Path(outcome['root'])
                if outcome['owned_children_remaining'] != 0 or not outcome['lock_held_at_finalization']:
                    raise AssertionError('finalization preceded descendant teardown')
                with (case / 'attempt.lock').open('a+b') as probe:
                    fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                for pid_file in ('proxy-start.json', 'exporter-ready.json', 'group-child-pid.json', 'detached-pid.json'):
                    if (root / pid_file).exists():
                        assert_dead(json.loads((root / pid_file).read_text())['pid'])
                if (root / 'racer-ready.json').exists():
                    assert_dead(json.loads((root / 'racer-ready.json').read_text())['pid'])
                expected_as = limits.get('as_bytes', 1073741824)
                expected_file = limits.get('file_bytes', 2147483648)
                for limit_file in ('limits.json', 'descendant-limits.json'):
                    if json.loads((root / limit_file).read_text()) != {
                            'as': [expected_as, expected_as], 'fsize': [expected_file, expected_file], 'core': [0, 0]}:
                        raise AssertionError('descendant resource limits differ from the launch envelope')
                transport = json.loads((root / 'transport.json').read_text())
                if transport != {'environment_clean': True, 'curl_exit': 0, 'local_body_matches': True}:
                    raise AssertionError('private curl socket route or child environment failed')
                proxy_start = json.loads((root / 'proxy-start.json').read_text())
                if not proxy_start['proxy_environment_present'] or proxy_start['pgid'] != outcome['owned_pgid']:
                    raise AssertionError('proxy environment or owned process group changed')
                if proxy_start['limits']['as'] == [expected_as, expected_as]:
                    raise AssertionError('exporter AS cap also covered the proxy')
                exporter_start = json.loads((root / 'exporter-ready.json').read_text())
                if exporter_start['pgid'] != outcome['owned_pgid']:
                    raise AssertionError('exporter escaped the owned timeout group')
                if (root / 'group-child-ready.json').exists():
                    if json.loads((root / 'group-child-ready.json').read_text())['pgid'] != outcome['owned_pgid']:
                        raise AssertionError('ordinary exporter descendant left the owned group')
                if (root / 'detached-ready.json').exists():
                    if json.loads((root / 'detached-ready.json').read_text())['pgid'] == outcome['owned_pgid']:
                        raise AssertionError('orphan control did not exercise a separate session')
                if name == 'normal':
                    if code != 0 or outcome['raw_timeout_returncode'] != 0 or outcome['raw_exporter_returncode'] != 0 or not outcome['synthetic_qualified'] or outcome['qualified_corpus']:
                        raise AssertionError('normal bounded child did not retain zero and synthetic qualification')
                    controls = []
                    for reason in ('directory-limit', 'wall-expiry', 'descendants-after-exit', 'observer-error'):
                        errors = guard.qualification_errors(root, 0, reason, name)
                        if errors != ['guard-stopped']:
                            raise AssertionError('raw-zero raced metadata bypassed the guard reason')
                        controls.append({'guard_reason': reason, 'raw_timeout_returncode': 0, 'errors': errors})
                    write_json(output / 'raw-zero-qualification-controls.json', controls)
                elif name in ('pidfd-exit-before-track', 'pidfd-enoent-ended'):
                    if (code, outcome['raw_timeout_returncode'], outcome['raw_exporter_returncode'],
                            outcome['guard_reason'], outcome['synthetic_qualified'], outcome['qualified_corpus']) != (
                            0, 0, 0, None, True, False):
                        raise AssertionError('verified ordinary exit-before-track did not retain normal raw zero qualification')
                elif name not in THREAD_REJECTION_CASES:
                    if code == 0 or outcome['synthetic_qualified'] or outcome['qualified_corpus'] or (root / 'corpus.jsonl.receipt.json').exists():
                        raise AssertionError('failed or limited attempt left a qualified adjacent receipt')
                    if not (root / 'rejected-receipt.json').is_file():
                        raise AssertionError('raced success metadata was not retained separately')
                    raced = json.loads((root / 'rejected-receipt.json').read_text())
                    raced_identity = {'published': True, **guard.file_identity(root / 'corpus.jsonl')}
                    if (raced.get('complete') is not True or raced.get('stage') != 'complete'
                            or raced.get('exit_code') != 0 or raced.get('corpus') != raced_identity):
                        raise AssertionError('refusal control did not retain a matching complete success receipt')
                    if name == 'child-failure' and (code, outcome['raw_timeout_returncode'], outcome['raw_exporter_returncode'], outcome['guard_reason']) != (23, 23, 23, None):
                        raise AssertionError('child failure raw exit was rewritten')
                    if name.startswith('directory-') and outcome['guard_reason'] != 'directory-limit':
                        raise AssertionError('sampled directory crossing lost its guard reason')
                    if name.startswith('directory-') and outcome['directory_peak_sampled_bytes'] < 524288:
                        raise AssertionError('directory control did not reach its sampled threshold')
                    if name == 'directory-exit-success' and (
                            outcome['raw_timeout_returncode'] != 0 or outcome['raw_exporter_returncode'] != 0):
                        raise AssertionError('final directory sample did not retain the child and timeout zero exits')
                    if name in ('wall-term', 'wall-kill') and outcome['guard_reason'] != 'wall-expiry':
                        raise AssertionError('wall expiry lost its guard reason')
                    if name == 'wall-term' and outcome['raw_timeout_returncode'] != 124:
                        raise AssertionError('cooperative timeout did not retain raw exit 124')
                    if name == 'wall-kill' and outcome['raw_timeout_returncode'] not in (-9, 137):
                        raise AssertionError('timeout KILL did not retain its original raw exit')
                    if name == 'memory-limit' and (code, outcome['raw_exporter_returncode']) != (73, 73):
                        raise AssertionError('AS refusal raw exit was rewritten')
                    if name == 'file-limit' and (code, outcome['raw_exporter_returncode']) != (153, -25):
                        raise AssertionError('FSIZE refusal raw exit was rewritten')
                    if name == 'core-limit' and (code, outcome['raw_exporter_returncode']) != (134, -6):
                        raise AssertionError('CORE control raw exit was rewritten')
                    if name == 'orphan-descendant' and (outcome['guard_reason'], outcome['raw_timeout_returncode']) != ('descendants-after-exit', 0):
                        raise AssertionError('early proxy exit hid its detached descendant')
                    if name in ('directory-raced-success', 'wall-term') and not (root / 'raced-success.json').exists():
                        raise AssertionError('success metadata race did not execute')
                    if name == 'wall-term' and outcome['raw_exporter_returncode'] != 0:
                        raise AssertionError('wall success race did not retain its original exporter zero exit')
                if name in OWNERSHIP_CASES and not (root / 'pidfd-fault.json').is_file():
                    raise AssertionError('intended owned racer acquisition was not reached; inspect ownership and natural-pidfd-errors.json; no natural capability failure is waived')
                if name in OWNERSHIP_CASES:
                    racer_pid = json.loads((root / 'racer-ready.json').read_text())['pid']
                    fault = json.loads((root / 'pidfd-fault.json').read_text())['observations']
                    evidence = outcome['ownership']
                    if not fault or any(item['pid'] != racer_pid for item in fault):
                        raise AssertionError('owned pidfd acquisition barrier did not execute')
                    thread = json.loads((root / 'proxy-thread-ready.json').read_text())
                    covered = [item for item in evidence['threads']
                               if item['tid'] == thread['tid'] and item['tgid'] == thread['tgid']]
                    if (thread['tid'] == thread['tgid'] or not covered
                            or covered[0]['classification'] != 'thread-covered-by-owned-pidfd'
                            or covered[0]['pgid'] != thread['pgid']
                            or covered[0]['ppid'] != thread['ppid']
                            or covered[0]['start'] is None or covered[0]['tgid_start'] is None):
                        raise AssertionError('real nonleader thread was not verified through its owned process pidfd')
                    if any(item['pid'] == thread['tid'] for item in evidence['unverified']):
                        raise AssertionError('verified process membership was still treated as a standalone pidfd target')
                    if name in ('pidfd-enoent-live', 'pidfd-permission-live',
                                'pidfd-enoent-unknown', 'pidfd-facility-live'):
                        expected_errno = (1 if name == 'pidfd-permission-live' else
                                          38 if name == 'pidfd-facility-live' else 2)
                        unknown = [item for item in evidence['unverified']
                                   if item['pid'] == racer_pid and item['errno'] == expected_errno]
                        classification = ('liveness-or-identity-unknown' if name == 'pidfd-enoent-unknown'
                                          else 'live-without-pidfd')
                        category = ('permission' if expected_errno == 1 else
                                    'facility' if expected_errno == 38 else 'lookup')
                        if (outcome['guard_reason'] != 'ownership-unverified' or not unknown
                                or unknown[0]['errno'] != expected_errno
                                or unknown[0]['classification'] != classification
                                or unknown[0]['error_category'] != category
                                or unknown[0]['state'] in ('Z', 'X', 'x')):
                            raise AssertionError('unverified identity silently qualified or lost its actual classification')
                        if any(item['at_open'] != 'live' or item['errno'] != expected_errno for item in fault):
                            raise AssertionError('unknown ownership control did not retain a real live owned child')
                    else:
                        ended = [item for item in evidence['ended'] if item['pid'] == racer_pid]
                        phase = 'teardown' if name.startswith('pidfd-teardown-') else 'supervision'
                        if (not ended or ended[0]['basis'] != 'procfs-absent-and-esrch'
                                or ended[0]['phase'] != phase
                                or ended[0]['start'] != fault[0]['before']['start']
                                or ended[0]['errno'] != fault[0]['errno']
                                or any(item['at_open'] != 'absent' for item in fault)):
                            raise AssertionError('exit-before-acquisition lost its verified identity, errno or rediscovery phase')
                        if name != 'pidfd-exit-before-track' and ended[0]['errno'] != 2:
                            raise AssertionError('retained ENOENT branch was not exercised')
                        if name.startswith('pidfd-teardown-'):
                            if outcome['guard_reason'] != 'supervisor-error':
                                raise AssertionError('teardown race rewrote the original guard reason')
                            if not outcome['supervisor_error'] or outcome['supervisor_error']['type'] != 'ValueError':
                                raise AssertionError('injected supervisor failure was not retained separately from raw exits')
                            if name == 'pidfd-teardown-discovery-error' and not any(
                                    item['operation'] == 'discover' and item['type'] == 'RuntimeError'
                                    for item in evidence['teardown_errors']):
                                raise AssertionError('teardown rediscovery failure bypassed retained refusal finalization')
                    leader_exit = json.loads((case / 'leader-exit-observed.json').read_text())['returncode']
                    if outcome['raw_timeout_returncode'] != leader_exit:
                        raise AssertionError('ownership handling rewrote the real leader wait status')
                    expected_wrapper = leader_exit if leader_exit >= 0 else 128 - leader_exit
                    if outcome['guard_reason'] is not None and expected_wrapper == 0:
                        expected_wrapper = 70
                    if code != expected_wrapper:
                        raise AssertionError('ownership handling replaced a real nonzero timeout exit')
                    if json.loads((root / 'guard-result.json').read_text()) != outcome:
                        raise AssertionError('ownership refusal finalization did not retain its complete result')
                    if (root / 'child-result.json').exists():
                        child_exit = json.loads((root / 'child-result.json').read_text())['raw_exporter_returncode']
                        if outcome['raw_exporter_returncode'] != child_exit:
                            raise AssertionError('ownership handling rewrote the real exporter wait status')
                    elif outcome['raw_exporter_returncode'] is not None:
                        raise AssertionError('ownership handling invented an unobserved exporter wait status')
                if list(root.glob('core')) or list(root.glob('core.*')):
                    raise AssertionError('zero CORE limit left a core file')
            if unrelated.poll() is not None or (output / 'unrelated-term.json').exists():
                raise AssertionError('guard signalled an unrelated owned control')
            captured = (case / 'stdout.json').read_bytes() + (case / 'stderr.bin').read_bytes()
            if BODY in captured or PROXY_MARKER.encode() in captured:
                raise AssertionError('guard printed a response body or environment marker')
            if name in THREAD_REJECTION_CASES:
                if guard.source_identities() != before:
                    raise AssertionError('staged sources changed during the selected rejection proof')
                assert_thread_rejection(case, root, name, outcome, code)
            if name in ATTRIBUTION_CASES:
                if guard.source_identities() != before:
                    raise AssertionError('staged sources changed during the selected attribution proof')
                assert_attribution(case, root, name, outcome)
            results.append({'name': name, 'observed_exit': code, 'outcome': outcome, 'status': 'pass'})
        if guard.source_identities() != before:
            raise AssertionError('staged sources changed during the proof')
        write_json(output / 'results.json', {'schema': 1, 'status': 'pass', 'mode': 'synthetic-only',
                   'cases': results, 'source_identities': before, 'private_api_calls': 0,
                   'selection': 'complete' if selection is None else sorted(selection),
                   'retained_21_reattested': False, 'thread_rejection_control': bypass,
                   'attribution_control': site_control,
                   'identity_refusal_control': identity_control,
                   'identity_diagnostic_control': diagnostic_control,
                   'accepted_exporter_matrix_executed': False, 'unrelated_survived': True})
        print(json.dumps({'status': 'pass', 'cases': len(results), 'results': str(output / 'results.json'),
                          'mode': 'synthetic-only'}, sort_keys=True))
        return 0
    finally:
        if active is not None and active.poll() is None:
            active.send_signal(signal.SIGTERM)
            active.wait(timeout=8)
        if unrelated is not None and unrelated.poll() is None:
            unrelated.terminate()
            try:
                unrelated.wait(timeout=1)
            except subprocess.TimeoutExpired:
                unrelated.kill()
                unrelated.wait()


def main():
    os.umask(0o077)
    if len(sys.argv) > 1 and sys.argv[1] == '_child':
        return synthetic_child(*sys.argv[2:])
    if len(sys.argv) > 1 and sys.argv[1] == '_proxy':
        return synthetic_proxy(sys.argv[2:])
    if len(sys.argv) > 1 and sys.argv[1] == '_attempt':
        return synthetic_attempt(sys.argv[2])
    if len(sys.argv) > 1 and sys.argv[1] == '_limits':
        write_json(Path(sys.argv[2]), limits_record())
        return 0
    if len(sys.argv) > 1 and sys.argv[1] == '_linger':
        linger(Path(sys.argv[2]), sys.argv[3])
        return 0
    if len(sys.argv) == 3 and sys.argv[1] == '_racer':
        return racer(Path(sys.argv[2]))
    if len(sys.argv) == 4 and sys.argv[1] == '_identity-helper':
        return identity_helper(Path(sys.argv[2]), Path(sys.argv[3]))
    selection = None
    site_control = None
    identity_control = False
    diagnostic_control = None
    if len(sys.argv) == 4 and sys.argv[1] == '--ownership-only' and sys.argv[2] == '--output':
        selection, output = set(OWNERSHIP_CASES), sys.argv[3]
    elif len(sys.argv) == 4 and sys.argv[1] == '--thread-rejection-only' and sys.argv[2] == '--output':
        selection, output = set(THREAD_REJECTION_CASES), sys.argv[3]
    elif len(sys.argv) == 4 and sys.argv[1] == '--attribution-only' and sys.argv[2] == '--output':
        selection, output = set(ATTRIBUTION_CASES), sys.argv[3]
    elif len(sys.argv) == 4 and sys.argv[1] == '--identity-only' and sys.argv[2] == '--output':
        selection, output = set(IDENTITY_CASES), sys.argv[3]
    elif len(sys.argv) == 4 and sys.argv[1] == '--identity-refusal-control' and sys.argv[2] == '--output':
        selection, output, identity_control = {'identity-pid-mismatch'}, sys.argv[3], True
    elif (len(sys.argv) == 5 and sys.argv[1] == '--identity-diagnostic-control'
          and sys.argv[2] in IDENTITY_DIAGNOSTIC_CONTROLS and sys.argv[3] == '--output'):
        diagnostic_control = sys.argv[2]
        selection, output = {IDENTITY_DIAGNOSTIC_CONTROLS[diagnostic_control]}, sys.argv[4]
    elif (len(sys.argv) == 5 and sys.argv[1] == '--attribution-control'
          and sys.argv[2] in ('missing-site', 'wrong-line') and sys.argv[3] == '--output'):
        selection, output, site_control = {'pidfd-teardown-exit'}, sys.argv[4], sys.argv[2]
    elif (len(sys.argv) == 5 and sys.argv[1] == '--case'
          and sys.argv[2] in OWNERSHIP_CASES + THREAD_REJECTION_CASES + tuple(IDENTITY_CASES)
          and sys.argv[3] == '--output'):
        selection, output = {sys.argv[2]}, sys.argv[4]
    elif len(sys.argv) == 5 and sys.argv[1] == '--thread-rejection-control' and sys.argv[2] in THREAD_REJECTION_CASES and sys.argv[3] == '--output':
        selection, output = {sys.argv[2]}, sys.argv[4]
    elif len(sys.argv) == 3 and sys.argv[1] == '--output':
        output = sys.argv[2]
    else:
        print('usage: lifecycle_proof.py [--ownership-only | --thread-rejection-only | --attribution-only | --identity-only | --identity-refusal-control | --identity-diagnostic-control <missing|malformed|wrong-operand|wrong-caller|wrong-phase> | --case <selected-case> | --thread-rejection-control <thread-case> | --attribution-control <missing-site|wrong-line>] --output /legion/scratch/tmp/<fresh-name>', file=sys.stderr)
        return 2
    try:
        bypass = next(iter(selection)) if sys.argv[1] == '--thread-rejection-control' else None
        return proof(Path(output), selection, bypass, site_control, identity_control, diagnostic_control)
    except (AssertionError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(json.dumps({'status': 'fail', 'error_type': type(error).__name__, 'error': str(error)}, sort_keys=True))
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
