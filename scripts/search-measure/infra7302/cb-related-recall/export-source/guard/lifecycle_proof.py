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
import signal
import socketserver
import subprocess
import sys
import threading
import textwrap
import time

HERE = Path(__file__).resolve().parent
VOLUME = Path('/legion/scratch/tmp')
POD_LOCK = VOLUME / 'pod.lock'
PYTHON = '/usr/bin/python3'
EXPORTER_SHA = '4ec211e58b8e7368c92f3f240527bfbd799e370d3c12f5d24cc493f35ec97112'
HELPER_SHA = '86012313373d01da10d32f81b40c27ea3251234b727c2999535deccaadd54914'
BODY = b'SYNTHETIC_RESPONSE_BODY_MUST_NOT_PRINT'
PROXY_MARKER = 'SYNTHETIC_PROXY_ENV_MUST_NOT_REACH_CHILD'
OWNERSHIP_CASES = (
    'pidfd-exit-before-track', 'pidfd-enoent-ended', 'pidfd-enoent-live',
    'pidfd-permission-live', 'pidfd-enoent-unknown', 'pidfd-facility-live',
    'pidfd-teardown-exit', 'pidfd-teardown-discovery-error',
)
THREAD_REJECTION_CASES = ('thread-membership-rejected', 'thread-owner-pin-rejected')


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
                raise ValueError('synthetic supervisor failure after owned racer arming')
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
            raise RuntimeError('synthetic teardown discovery failure')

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

    try:
        code, outcome = guard.run_attempt(
            mode='synthetic', envelope=envelope, root_parent=case, lock_path=case / 'attempt.lock',
            proxy_prefix=[PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_proxy'],
            exporter=HERE / 'synthetic-exporter.sh', project=spec['scenario'], admission_probe=admission)
    finally:
        if originals is not None:
            originals()
    print(json.dumps(outcome, sort_keys=True))
    return code


def assert_dead(pid):
    if Path('/proc', str(pid)).exists():
        raise AssertionError('owned descendant remains after lock release')


def proof(output, selection=None, bypass=None):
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
            results.append({'name': name, 'observed_exit': code, 'outcome': outcome, 'status': 'pass'})
        if guard.source_identities() != before:
            raise AssertionError('staged sources changed during the proof')
        write_json(output / 'results.json', {'schema': 1, 'status': 'pass', 'mode': 'synthetic-only',
                   'cases': results, 'source_identities': before, 'private_api_calls': 0,
                   'selection': 'complete' if selection is None else sorted(selection),
                   'retained_21_reattested': False, 'thread_rejection_control': bypass,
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
    selection = None
    if len(sys.argv) == 4 and sys.argv[1] == '--ownership-only' and sys.argv[2] == '--output':
        selection, output = set(OWNERSHIP_CASES), sys.argv[3]
    elif len(sys.argv) == 4 and sys.argv[1] == '--thread-rejection-only' and sys.argv[2] == '--output':
        selection, output = set(THREAD_REJECTION_CASES), sys.argv[3]
    elif len(sys.argv) == 5 and sys.argv[1] == '--case' and sys.argv[2] in OWNERSHIP_CASES + THREAD_REJECTION_CASES and sys.argv[3] == '--output':
        selection, output = {sys.argv[2]}, sys.argv[4]
    elif len(sys.argv) == 5 and sys.argv[1] == '--thread-rejection-control' and sys.argv[2] in THREAD_REJECTION_CASES and sys.argv[3] == '--output':
        selection, output = {sys.argv[2]}, sys.argv[4]
    elif len(sys.argv) == 3 and sys.argv[1] == '--output':
        output = sys.argv[2]
    else:
        print('usage: lifecycle_proof.py [--ownership-only | --thread-rejection-only | --case <selected-case> | --thread-rejection-control <thread-case>] --output /legion/scratch/tmp/<fresh-name>', file=sys.stderr)
        return 2
    try:
        bypass = next(iter(selection)) if sys.argv[1] == '--thread-rejection-control' else None
        return proof(Path(output), selection, bypass)
    except (AssertionError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(json.dumps({'status': 'fail', 'error_type': type(error).__name__, 'error': str(error)}, sort_keys=True))
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
