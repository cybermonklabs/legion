#!/usr/bin/env python3
import argparse
from collections import deque
import ctypes
from dataclasses import asdict, dataclass
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import signal
import stat
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
SOURCE = HERE.parent
VOLUME = Path('/legion/scratch/tmp')
POD_LOCK = VOLUME / 'pod.lock'
DISPATCH = '/opt/legion/pi-envoy/bin/dispatch'
PYTHON = '/usr/bin/python3'
EXPORTER = SOURCE / 'packages/envoy/scripts/related-recall.sh'
HELPER = SOURCE / 'packages/envoy/scripts/lib/dispatch-export.sh'
APPROVED = {
    EXPORTER: '4ec211e58b8e7368c92f3f240527bfbd799e370d3c12f5d24cc493f35ec97112',
    HELPER: '86012313373d01da10d32f81b40c27ea3251234b727c2999535deccaadd54914',
    SOURCE / 'source-hashes.json': 'b1c2a6c0bcc45969bf397e28370b8c56ff69098c62ddc2be47caa43abce60a6e',
}


@dataclass(frozen=True)
class Envelope:
    as_bytes: int = 1073741824
    file_bytes: int = 2147483648
    core_bytes: int = 0
    wall_seconds: float = 10800
    kill_seconds: float = 5
    sample_seconds: float = 1
    directory_bytes: int = 8589934592
    memory_free_bytes: int = 8589934592
    disk_free_bytes: int = 16106127360


PRODUCTION = Envelope()


def file_identity(path):
    digest = hashlib.sha256()
    size = 0
    with Path(path).open('rb') as stream:
        while block := stream.read(1024 * 1024):
            digest.update(block)
            size += len(block)
    return {'sha256': digest.hexdigest(), 'bytes': size}


def source_identities():
    paths = list(APPROVED) + [
        HERE / 'export_guard.py', HERE / 'lifecycle_proof.py', HERE / 'synthetic-exporter.sh', HERE / 'README.md',
        Path(DISPATCH), Path('/opt/legion/pi-envoy/dist/dispatch.js'),
        Path('/usr/bin/timeout'), Path('/usr/bin/prlimit'), Path('/usr/bin/env'),
        Path('/usr/bin/bash'), Path(PYTHON), Path('/usr/bin/curl'), Path('/usr/bin/jq'),
        Path('/legion/scratch/tmp/ws-search-r5/packages/envoy-client/src/dispatch-proxy.ts'),
        Path('/legion/scratch/tmp/ws-search-r5/packages/envoy-client/src/dispatch-proxy-command.ts'),
    ]
    identities = {str(path): file_identity(path) for path in paths}
    for path, expected in APPROVED.items():
        if identities[str(path)]['sha256'] != expected:
            raise ValueError('approved staged source identity differs')
    return identities


def write_json(path, value):
    temporary = path.with_name(path.name + '.next')
    with temporary.open('w') as stream:
        json.dump(value, stream, sort_keys=True)
        stream.write('\n')
    temporary.chmod(0o600)
    temporary.replace(path)


def read_small_json(path):
    with path.open('rb') as stream:
        content = stream.read(65537)
    if len(content) > 65536:
        raise ValueError('metadata exceeds its bounded reader')
    value = json.loads(content)
    if not isinstance(value, dict):
        raise ValueError('metadata is not an object')
    return value


def qualification_errors(root, raw_exit, guard_reason, project):
    if guard_reason is not None:
        return ['guard-stopped']
    if raw_exit != 0:
        return ['process-exit']
    corpus = root / 'corpus.jsonl'
    receipt_path = root / 'corpus.jsonl.receipt.json'
    for path in (corpus, receipt_path):
        metadata = path.lstat()
        if not stat.S_ISREG(metadata.st_mode) or stat.S_IMODE(metadata.st_mode) != 0o600:
            return ['publication-file-type-or-mode']
    receipt = read_small_json(receipt_path)
    if (receipt.get('schema') != 1 or receipt.get('project') != project
            or receipt.get('complete') is not True or receipt.get('stage') != 'complete'
            or type(receipt.get('exit_code')) is not int or receipt['exit_code'] != 0
            or receipt.get('exporter_sha256') != APPROVED[EXPORTER]
            or receipt.get('helper_sha256') != APPROVED[HELPER]):
        return ['receipt-completion-or-source']
    identity = file_identity(corpus)
    if receipt.get('corpus') != {'published': True, **identity}:
        return ['corpus-receipt-identity']
    issues = {}
    pairs = []
    with corpus.open('rb') as stream:
        for line in stream:
            record = json.loads(line)
            if not isinstance(record, dict):
                return ['corpus-record']
            if record.get('record') == 'issue':
                key = record.get('key')
                if not isinstance(key, str) or not key or key in issues or not isinstance(record.get('status'), str):
                    return ['issue-census']
                issues[key] = record['status']
            elif record.get('record') == 'pair':
                if record.get('direction') not in ('forward', 'reversed'):
                    return ['pair-direction']
                fields = tuple(record.get(key) for key in ('closed', 'survivor', 'query', 'target'))
                if any(not isinstance(value, str) or not value for value in fields):
                    return ['pair-endpoints']
                pairs.append((record['direction'], *fields))
            else:
                return ['corpus-record']
    if not issues:
        return ['empty-corpus']
    pair_keys = set()
    for direction, closed, survivor, query, target in pairs:
        expected = (closed, survivor) if direction == 'forward' else (survivor, closed)
        pair_key = tuple(sorted((closed, survivor)))
        if (closed == survivor or issues.get(closed) != 'done' or survivor not in issues
                or (query, target) != expected or pair_key in pair_keys):
            return ['pair-census']
        pair_keys.add(pair_key)
    done = sum(status == 'done' for status in issues.values())
    forward = sum(pair[0] == 'forward' for pair in pairs)
    expected_census = {'done_issues': done, 'pairs_kept': len(pairs), 'forward': forward, 'reversed': len(pairs) - forward}
    if receipt.get('census') != expected_census:
        return ['receipt-census']
    counters = receipt.get('counters')
    expected_counters = {'issues_listed': len(issues), 'issues_read': len(issues), 'issues_exported': len(issues),
                         'done_issues_read': done, 'pair_records': len(pairs), 'pairs_kept': len(pairs)}
    if (not isinstance(counters, dict)
            or any(type(counters.get(key)) is not int or counters[key] != value for key, value in expected_counters.items())
            or type(counters.get('pairs_found')) is not int or counters['pairs_found'] < len(pairs)):
        return ['receipt-counters']
    return []


def child_main(root, exporter, project):
    process = None

    def group_signal(_number, _frame):
        # Group signals already reach the exporter; the recorder must retain its raw wait status.
        pass

    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(number, group_signal)
    result = {'schema': 1, 'raw_exporter_returncode': None, 'qualification_errors': ['exporter-not-ended'],
              'publication_identities': None}
    try:
        process = subprocess.Popen(['/usr/bin/bash', str(exporter), project, str(root / 'corpus.jsonl')],
                                   cwd=root, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                   stderr=subprocess.DEVNULL)
        raw = process.wait()
        result['raw_exporter_returncode'] = raw
        result['qualification_errors'] = ['process-exit'] if raw != 0 else ['census-not-ended']
        write_json(root / 'child-result.json', result)
        if raw == 0:
            try:
                result['qualification_errors'] = qualification_errors(root, raw, None, project)
                if not result['qualification_errors']:
                    result['publication_identities'] = {
                        name: file_identity(root / name) for name in ('corpus.jsonl', 'corpus.jsonl.receipt.json')}
            except (OSError, ValueError, TypeError, KeyError, MemoryError, RecursionError):
                result['qualification_errors'] = ['bounded-census-refused']
            write_json(root / 'child-result.json', result)
        if raw != 0:
            return raw if raw >= 0 else 128 - raw
        return 0 if not result['qualification_errors'] else 65
    except OSError:
        result['qualification_errors'] = ['exporter-cannot-start']
        write_json(root / 'child-result.json', result)
        return 126
    finally:
        if process is not None and process.returncode is None:
            process.wait()


def seconds(value):
    return f'{value:g}s'


def launch_manifest(mode, envelope, root, proxy_prefix, exporter, project):
    environment = {
        'PATH': '/usr/bin:/bin', 'HOME': str(root / 'home'), 'TMPDIR': str(root / 'tmp'),
        'CURL_HOME': str(root / 'curl'), 'DISPATCH_URL': 'http://dispatch',
        'DISPATCH_TOKEN_FILE': str(root / 'dummy-token'), 'DISPATCH_PROXY_SOCKET': str(root / 'd.sock'),
        'LANG': 'C.UTF-8', 'LC_ALL': 'C.UTF-8', 'NO_PROXY': '*', 'PYTHONDONTWRITEBYTECODE': '1',
    }
    child = ['/usr/bin/env', '-i', *(f'{key}={value}' for key, value in environment.items()),
             '/usr/bin/prlimit', '--core=0:0', f'--as={envelope.as_bytes}:{envelope.as_bytes}',
             f'--fsize={envelope.file_bytes}:{envelope.file_bytes}', '--', PYTHON, '-B',
             str(HERE / 'export_guard.py'), '_child', str(root), str(exporter), project]
    proxy = [*proxy_prefix, 'proxy', '--socket', str(root / 'd.sock'), '--', *child]
    command = ['/usr/bin/timeout', '--signal=TERM', '--kill-after=' + seconds(envelope.kill_seconds),
               seconds(envelope.wall_seconds), *proxy]
    return {
        'schema': 1, 'mode': mode, 'root': str(root), 'envelope': asdict(envelope),
        'timeout_argv': command, 'proxy_argv': proxy, 'bounded_child_argv': child,
        'exporter_argv': ['/usr/bin/bash', str(exporter), project, str(root / 'corpus.jsonl')],
        'child_environment': environment, 'proxy_environment': 'inherited unchanged; never enumerated',
        'directory_measure': 'max(logical bytes, allocated bytes), unique inode, no symlink traversal',
        'directory_bound': 'sampled once per second, not a quota; writes can overshoot between samples',
        'proxy_scope': 'Dispatch reads and idempotent comment POSTs; not GET-only enforcement',
        'memory_scope': 'per-descendant virtual address space; proxy outside AS cap; not aggregate RSS',
    }


def pod_memory_free():
    memberships = {}
    for line in Path('/proc/self/cgroup').read_text().splitlines():
        _hierarchy, controllers, relative = line.split(':', 2)
        memberships[controllers] = Path(relative)
    candidates = []
    for line in Path('/proc/self/mountinfo').read_text().splitlines():
        left, right = line.split(' - ', 1)
        fields, mounted = left.split(), right.split()
        kind = mounted[0]
        if kind == 'cgroup2' and '' in memberships:
            member = memberships['']
            limit_name, current_name = 'memory.max', 'memory.current'
        elif kind == 'cgroup' and 'memory' in mounted[2].split(','):
            member = next((path for controllers, path in memberships.items() if 'memory' in controllers.split(',')), None)
            if member is None:
                continue
            limit_name, current_name = 'memory.limit_in_bytes', 'memory.usage_in_bytes'
        else:
            continue
        mount_root = Path(fields[3])
        mountpoint = Path(fields[4])
        try:
            relative = member.relative_to(mount_root)
        except ValueError:
            continue
        directory = mountpoint / relative
        while directory == mountpoint or mountpoint in directory.parents:
            limit_path, current_path = directory / limit_name, directory / current_name
            if limit_path.is_file() and current_path.is_file():
                limit = limit_path.read_text().strip()
                if limit != 'max' and 0 < int(limit) < 2 ** 60:
                    current = int(current_path.read_text())
                    candidates.append((max(0, int(limit) - current), str(directory), int(limit), current))
            if directory == mountpoint:
                break
            directory = directory.parent
    if not candidates:
        raise ValueError('no finite visible pod memory cgroup')
    free, basis, limit, current = min(candidates)
    return {'memory_free_bytes': free, 'memory_basis': basis, 'memory_limit_bytes': limit, 'memory_current_bytes': current}


def admission(root_parent):
    result = pod_memory_free()
    volume = os.statvfs(root_parent)
    result['disk_free_bytes'] = volume.f_bavail * volume.f_frsize
    return result


def directory_size(root):
    seen = set()
    total = 0
    pending = [root]
    while pending:
        path = pending.pop()
        try:
            metadata = path.lstat()
        except FileNotFoundError:
            continue
        identity = (metadata.st_dev, metadata.st_ino)
        if identity in seen:
            continue
        seen.add(identity)
        total += max(metadata.st_size, metadata.st_blocks * 512)
        if stat.S_ISDIR(metadata.st_mode):
            try:
                with os.scandir(path) as entries:
                    pending.extend(Path(entry.path) for entry in entries)
            except FileNotFoundError:
                continue
    return total


def read_process_stat(path):
    try:
        raw = path.read_text()
    except (FileNotFoundError, ProcessLookupError):
        return None
    fields = raw[raw.rfind(')') + 2:].split()
    return {'state': fields[0], 'ppid': int(fields[1]), 'pgid': int(fields[2]), 'start': int(fields[19])}


def process_stat(pid):
    return read_process_stat(Path('/proc', str(pid), 'stat'))


def identity_refusal_error(identity, pid):
    tgid = identity.get('Tgid')
    error = ValueError('procfs task identity is incomplete or inconsistent')
    error.identity_operands = (
        'missing' if 'Pid' not in identity else 'match' if identity['Pid'] == pid else 'mismatch',
        'missing' if tgid is None else 'nonnumeric' if tgid == 'nonnumeric' else
        'positive' if tgid > 0 else 'zero' if tgid == 0 else 'negative',
    )
    return error


def process_tgid(pid):
    try:
        lines = Path('/proc', str(pid), 'status').read_text().splitlines()
    except (FileNotFoundError, ProcessLookupError):
        return None
    identity = {}
    for line in lines:
        name, separator, value = line.partition(':')
        if separator and name in ('Pid', 'Tgid'):
            try:
                identity[name] = int(value.strip())
            except ValueError as error:
                diagnostic = {}
                for field in lines:
                    key, separator, value = field.partition(':')
                    if separator and key in ('Pid', 'Tgid'):
                        try:
                            diagnostic[key] = int(value.strip())
                        except ValueError:
                            diagnostic[key] = 'nonnumeric'
                error.identity_operands = identity_refusal_error(diagnostic, pid).identity_operands
                raise
    if identity.get('Pid') != pid or identity.get('Tgid', 0) <= 0:
        raise identity_refusal_error(identity, pid)
    return identity['Tgid']


def children_of(pid):
    result = set()
    try:
        tasks = list(Path('/proc', str(pid), 'task').iterdir())
    except (FileNotFoundError, ProcessLookupError):
        if pid == os.getpid():
            raise
        return result
    for task in tasks:
        try:
            result.update(int(value) for value in (task / 'children').read_text().split())
        except (FileNotFoundError, ProcessLookupError):
            if pid == os.getpid() and task.name == str(pid):
                raise
            continue
    return result


def guard_exception_site(error):
    site = {'function': None, 'line': None}
    trace = error.__traceback__
    while trace is not None:
        code = trace.tb_frame.f_code
        identifier = next((name for allowed, name in _GUARD_SITE_CODES if code is allowed), None)
        if identifier is not None and trace.tb_frame.f_globals is globals():
            site = {'function': identifier, 'line': trace.tb_lineno}
        trace = trace.tb_next
    return site


def guard_identity_refusal(error, owned):
    operands = getattr(error, 'identity_operands', None)
    if (type(error) is not ValueError or not isinstance(operands, tuple) or len(operands) != 2
            or operands[0] not in ('missing', 'match', 'mismatch')
            or operands[1] not in ('missing', 'positive', 'zero', 'negative', 'nonnumeric')
            or operands == ('match', 'positive') or owned is None
            or owned.phase not in ('supervision', 'teardown')):
        return None
    frames = []
    trace = error.__traceback__
    origin = None
    while trace is not None:
        code = trace.tb_frame.f_code
        origin = next((name for allowed, name in _GUARD_SITE_CODES if code is allowed), None)
        if trace.tb_frame.f_globals is not globals():
            origin = None
        if origin is not None:
            frames.append(origin)
        trace = trace.tb_next
    if origin != 'process_tgid':
        return None
    caller = frames[-2] if len(frames) >= 2 else None
    if caller not in ('OwnedRun.track', 'OwnedRun.thread_owner', 'OwnedRun.reap_adopted'):
        caller = 'unknown'
    return {'pid_class': operands[0], 'tgid_class': operands[1],
            'caller': caller, 'phase': owned.phase}


def enable_ownership():
    if children_of(os.getpid()):
        raise ValueError('supervisor must start without other children')
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(36, 1, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), 'child subreaper unavailable')
    descriptor = os.pidfd_open(os.getpid(), 0)
    try:
        signal.pidfd_send_signal(descriptor, 0)
    finally:
        os.close(descriptor)


class OwnedRun:
    def __init__(self, command, root):
        self.process = subprocess.Popen(command, cwd=root, stdin=subprocess.DEVNULL,
                                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                        start_new_session=True)
        self.leader = self.process.pid
        self.known = {}
        self.pending = {}
        self.ended = {}
        self.unverified = {}
        self.threads = {}
        self.discovery_errors = []
        self.teardown_errors = []
        self.phase = 'supervision'
        self.adopted_reaped = 0
        self.group_signals = set()
        self.escaped_signals = set()
        self.discovery_complete = False
        try:
            self.track(self.leader)
        except (OSError, ValueError, RuntimeError) as error:
            self.note_error('leader-track', error)

    def note_error(self, operation, error):
        self.discovery_complete = False
        entry = {'operation': operation, 'type': type(error).__name__,
                 'errno': getattr(error, 'errno', None), 'phase': self.phase}
        entries = self.teardown_errors if self.phase == 'teardown' else self.discovery_errors
        if entry not in entries:
            entries.append(entry)

    def ended_basis(self, pid, before, after):
        if after is None:
            try:
                os.kill(pid, 0)
            except ProcessLookupError:
                return 'procfs-absent-and-esrch'
            except OSError:
                pass
        elif before is not None and after['start'] != before['start']:
            return 'identity-replaced'
        elif after['state'] in ('Z', 'X', 'x'):
            return 'exited-unreaped'
        return None

    def note_ended(self, pid, before, basis, number=None):
        entry = {'pid': pid, 'start': before['start'] if before else None,
                 'ppid': before['ppid'] if before else None, 'pgid': before['pgid'] if before else None,
                 'classification': 'verified-ended', 'basis': basis, 'errno': number, 'phase': self.phase}
        self.ended.setdefault((pid, entry['start']), entry)

    def note_pending(self, pid, before, after, number, tgid=None):
        basis = self.ended_basis(pid, before, after)
        if basis is not None:
            self.note_ended(pid, before, basis, number)
            if basis != 'exited-unreaped':
                self.pending.pop(pid, None)
                return
        category = ('lookup' if number in (errno.ENOENT, errno.ESRCH) else
                    'permission' if number in (errno.EPERM, errno.EACCES) else
                    'facility' if number in (errno.ENOSYS, errno.EINVAL, errno.ENODEV) else
                    'resource' if number in (errno.EMFILE, errno.ENFILE, errno.ENOMEM) else 'other')
        entry = {'pid': pid, 'tgid': tgid, 'start': before['start'] if before else None,
                 'ppid': before['ppid'] if before else None, 'pgid': before['pgid'] if before else None,
                 'state': after['state'] if after else None, 'errno': number, 'error_category': category,
                 'classification': 'verified-ended' if basis else
                                   'live-without-pidfd' if after is not None else 'liveness-or-identity-unknown',
                 'phase': self.phase, 'stat': before}
        self.pending[pid] = entry
        if basis is None:
            self.unverified.setdefault((pid, entry['start']), {key: value for key, value in entry.items() if key != 'stat'})

    def thread_owner(self, tid, before, tgid):
        leader = process_stat(tgid)
        member = read_process_stat(Path('/proc', str(tgid), 'task', str(tid), 'stat'))
        if (leader is None or process_tgid(tgid) != tgid or member is None
                or member['start'] != before['start'] or member['ppid'] != before['ppid']
                or member['pgid'] != before['pgid']
                or leader['ppid'] != before['ppid'] or leader['pgid'] != before['pgid']):
            self.note_pending(tid, before, process_stat(tid), None, tgid)
            return None
        self.track(tgid, leader)
        pinned = self.current(tgid)
        member = read_process_stat(Path('/proc', str(tgid), 'task', str(tid), 'stat'))
        if (tgid not in self.known or pinned is None or pinned['start'] != leader['start']
                or process_tgid(tid) != tgid or member is None
                or member['start'] != before['start'] or member['ppid'] != pinned['ppid']
                or member['pgid'] != pinned['pgid']):
            self.note_pending(tid, before, process_stat(tid), None, tgid)
            return None
        # A process pidfd covers its threads; opening a nonleader TID need not be supported.
        self.threads.setdefault((tid, before['start']), {
            'tid': tid, 'start': before['start'], 'tgid': tgid, 'tgid_start': pinned['start'],
            'ppid': pinned['ppid'], 'pgid': pinned['pgid'],
            'classification': 'thread-covered-by-owned-pidfd', 'phase': self.phase,
        })
        self.pending.pop(tid, None)
        return tgid

    def track(self, pid, before=None):
        if pid in self.known:
            if before is None or self.known[pid][0] == before['start']:
                return pid
            os.close(self.known.pop(pid)[1])
        before = process_stat(pid) if before is None else before
        if before is None:
            self.note_pending(pid, None, None, None)
            return
        tgid = process_tgid(pid)
        if tgid is None:
            self.note_pending(pid, before, process_stat(pid), None)
            return None
        if tgid != pid:
            return self.thread_owner(pid, before, tgid)
        try:
            descriptor = os.pidfd_open(pid, 0)
        except OSError as error:
            # Neither ENOENT nor ESRCH alone establishes this identity's liveness.
            self.note_pending(pid, before, process_stat(pid), error.errno, tgid)
            return
        try:
            after = process_stat(pid)
            if after is None or after['start'] != before['start']:
                self.note_pending(pid, before, after, None, tgid)
                return
            self.known[pid] = (after['start'], descriptor)
            self.pending.pop(pid, None)
            descriptor = None
        finally:
            if descriptor is not None:
                os.close(descriptor)
        return pid

    def current(self, pid):
        entry = self.known.get(pid)
        expected = entry[0] if entry is not None else self.pending.get(pid, {}).get('start')
        current = process_stat(pid)
        return current if expected is not None and current is not None and current['start'] == expected else None

    def reap_adopted(self, pid, current):
        if (pid == self.leader or current is None or current['ppid'] != os.getpid()
                or current['state'] not in ('Z', 'X', 'x') or process_tgid(pid) != pid):
            return False
        try:
            waited, _status = os.waitpid(pid, os.WNOHANG)
        except ChildProcessError:
            return False
        if waited:
            self.adopted_reaped += 1
        return bool(waited)

    def discover(self):
        self.discovery_complete = True
        pending = deque((pid, os.getpid()) for pid in sorted(children_of(os.getpid())))
        visited = set()
        traversed = set()
        while pending:
            pid, parent = pending.popleft()
            if pid in visited:
                continue
            visited.add(pid)
            candidate = process_stat(pid)
            if candidate is None:
                self.note_pending(pid, None, None, None)
                continue
            if candidate['ppid'] != parent:
                continue
            owner = self.track(pid, candidate) or pid
            current = self.current(owner)
            if current is not None and current['ppid'] == parent and owner not in traversed:
                traversed.add(owner)
                pending.extend((child, owner) for child in sorted(children_of(owner)))
        for pid in list(set(self.known) | set(self.pending)):
            entry = self.known.get(pid)
            waiting = self.pending.get(pid)
            before = waiting['stat'] if waiting is not None else {'start': entry[0]}
            current = process_stat(pid)
            reaped = self.reap_adopted(pid, current)
            basis = 'adopted-reaped' if reaped else self.ended_basis(pid, before, current)
            if waiting is not None and basis is not None:
                self.note_ended(pid, before, basis, waiting['errno'])
            if pid != self.leader and basis is not None and (reaped or basis != 'exited-unreaped'):
                if entry is not None:
                    os.close(self.known.pop(pid)[1])
                self.pending.pop(pid, None)

    def remaining(self):
        return (set(self.known) | set(self.pending)) - {self.leader}

    def drained(self):
        return (self.discovery_complete and not self.remaining()
                and children_of(os.getpid()) <= {self.leader})

    def ownership_failed(self):
        return bool(self.unverified or self.discovery_errors)

    def raw_exit(self):
        ended = os.waitid(os.P_PID, self.leader, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        if ended is None:
            return None
        return ended.si_status if ended.si_code == os.CLD_EXITED else -ended.si_status

    def signal_owned(self, number, include_group=True):
        # Popen owns the unreaped session leader until finish; its group id cannot be reused.
        if self.process.returncode is not None:
            raise RuntimeError('owned leader was reaped before signaling ended')
        if include_group and (number == signal.SIGKILL or number not in self.group_signals):
            try:
                os.killpg(self.leader, number)
            except ProcessLookupError:
                pass
            self.group_signals.add(number)
        for pid, (start, descriptor) in list(self.known.items()):
            current = self.current(pid)
            identity = (pid, start, number)
            if ((current is None or current['pgid'] != self.leader)
                    and (number == signal.SIGKILL or identity not in self.escaped_signals)):
                try:
                    signal.pidfd_send_signal(descriptor, number)
                except ProcessLookupError:
                    pass
                self.escaped_signals.add(identity)
        for pid in list(self.pending):
            current = self.current(pid)
            if (current is None or current['ppid'] != os.getpid()
                    or current['state'] in ('Z', 'X', 'x') or process_tgid(pid) != pid):
                continue
            # No concurrent reaper exists: an unreaped direct child reserves this numeric pid.
            identity = (pid, current['start'], number)
            if number == signal.SIGKILL or identity not in self.escaped_signals:
                try:
                    os.kill(pid, number)
                except ProcessLookupError:
                    pass
                self.escaped_signals.add(identity)

    def evidence(self):
        return {'ended': list(self.ended.values()), 'unverified': list(self.unverified.values()),
                'threads': list(self.threads.values()),
                'pending': [{key: value for key, value in entry.items() if key != 'stat'}
                            for entry in self.pending.values()],
                'adopted_reaped': self.adopted_reaped, 'discovery_errors': self.discovery_errors,
                'teardown_errors': self.teardown_errors}

    def finish(self):
        if not self.drained():
            raise RuntimeError('owned descendants remain before leader reap')
        raw = self.process.wait()
        for _start, descriptor in self.known.values():
            os.close(descriptor)
        self.known.clear()
        self.pending.clear()
        return raw


def validate_mode(mode, envelope, root_parent, lock_path, proxy_prefix, exporter):
    if mode == 'production':
        if (envelope != PRODUCTION or root_parent != VOLUME or lock_path != POD_LOCK
                or proxy_prefix != [DISPATCH] or exporter != EXPORTER):
            raise ValueError('production envelope and launch source are fixed')
    elif mode == 'synthetic':
        if (VOLUME not in root_parent.parents or lock_path != root_parent / 'attempt.lock'
                or proxy_prefix != [PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_proxy']
                or exporter != HERE / 'synthetic-exporter.sh'):
            raise ValueError('synthetic route must use the owned fixture source and issue volume')
        for name in ('as_bytes', 'file_bytes', 'wall_seconds', 'kill_seconds', 'directory_bytes'):
            if not 0 < getattr(envelope, name) <= getattr(PRODUCTION, name):
                raise ValueError('synthetic mechanism thresholds cannot raise a production cap')
        for name in ('core_bytes', 'sample_seconds', 'memory_free_bytes', 'disk_free_bytes'):
            if getattr(envelope, name) != getattr(PRODUCTION, name):
                raise ValueError('synthetic mode cannot change this admission or sampling rule')
    else:
        raise ValueError('mode must be production or synthetic')


def run_attempt(*, mode, envelope, root_parent, lock_path, proxy_prefix, exporter, project, admission_probe=None):
    os.umask(0o077)
    root_parent, lock_path, exporter = Path(root_parent).absolute(), Path(lock_path).absolute(), Path(exporter).absolute()
    validate_mode(mode, envelope, root_parent, lock_path, proxy_prefix, exporter)
    if mode == 'production' and (project != 'INFRA' or admission_probe is not None):
        raise ValueError('production project and admission source are fixed')
    result = {'schema': 1, 'mode': mode, 'started': False, 'root': None, 'wrapper_exit': 75,
              'guard_reason': None, 'raw_timeout_returncode': None, 'raw_exporter_returncode': None,
              'admission': {}, 'qualified_corpus': False, 'synthetic_qualified': False,
              'qualification_errors': [], 'owned_children_remaining': 0, 'lock_held_at_finalization': False,
              'supervisor_error': None, 'ownership': {}}
    with lock_path.open('a+b') as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            result['guard_reason'] = 'lock-busy'
            return 75, result
        try:
            result['admission'] = admission_probe() if admission_probe is not None else admission(root_parent)
            if result['admission']['memory_free_bytes'] < envelope.memory_free_bytes:
                result['guard_reason'] = 'admission-memory'
                return 75, result
            if result['admission']['disk_free_bytes'] < envelope.disk_free_bytes:
                result['guard_reason'] = 'admission-disk'
                return 75, result
            identities = source_identities()
            enable_ownership()
        except (OSError, ValueError, AttributeError, KeyError):
            result['guard_reason'] = 'admission-or-ownership-unavailable'
            return 75, result
        root = Path(tempfile.mkdtemp(prefix='run.', dir=root_parent))
        if len(os.fsencode(root / 'd.sock')) > 107:
            root.rmdir()
            result['guard_reason'] = 'socket-path-too-long'
            return 75, result
        for name in ('home', 'curl', 'tmp'):
            (root / name).mkdir(mode=0o700)
        (root / 'dummy-token').write_bytes(b'not-a-dispatch-credential\n')
        (root / 'dummy-token').chmod(0o600)
        (root / 'curl/.curlrc').write_text('unix-socket = ' + json.dumps(str(root / 'd.sock')) + '\nnoproxy = "*"\n')
        (root / 'curl/.curlrc').chmod(0o600)
        manifest = launch_manifest(mode, envelope, root, proxy_prefix, exporter, project)
        manifest['sources'] = identities
        write_json(root / 'launch.json', manifest)
        result['root'] = str(root)
        requested = []
        prior_handlers = {}
        for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            prior_handlers[number] = signal.signal(number, lambda caught, _frame: requested.append(caught) if not requested else None)
        owned = None
        ownership = {}
        reason = None
        stop_at = None
        last_sample = None
        final_sampled = False
        peak = 0
        samples = 0
        started_at = time.monotonic()
        operation = 'OwnedRun.__init__'
        try:
            owned = OwnedRun(manifest['timeout_argv'], root)
            result.update(started=True, owned_pgid=owned.leader)
            while True:
                operation = 'OwnedRun.discover'
                owned.discover()
                operation = 'time.monotonic'
                now = time.monotonic()
                operation = 'OwnedRun.raw_exit'
                raw = owned.raw_exit()
                if last_sample is None or now - last_sample >= envelope.sample_seconds or raw is not None and not final_sampled:
                    try:
                        operation = 'directory_size'
                        measured = directory_size(root)
                        peak = max(peak, measured)
                        samples += 1
                        if measured >= envelope.directory_bytes and reason is None:
                            reason = 'directory-limit'
                    except OSError:
                        if reason is None:
                            reason = 'observer-error'
                    last_sample = now
                    final_sampled = raw is not None
                operation = 'supervision'
                if requested and reason is None:
                    reason = 'signal-' + signal.Signals(requested[0]).name
                if reason is None and now - started_at >= envelope.wall_seconds:
                    reason = 'wall-expiry'
                operation = 'OwnedRun.remaining'
                remaining = owned.remaining()
                if raw is not None and remaining and reason is None:
                    reason = 'descendants-after-exit'
                operation = 'OwnedRun.ownership_failed'
                if reason is None and owned.ownership_failed():
                    reason = 'ownership-unverified'
                if reason is not None:
                    owned.phase = 'teardown'
                    if stop_at is None:
                        stop_at = (started_at + envelope.wall_seconds if reason == 'wall-expiry' else now) + envelope.kill_seconds
                    number = signal.SIGKILL if now >= stop_at else signal.SIGTERM
                    operation = 'OwnedRun.signal_owned'
                    owned.signal_owned(number, include_group=reason != 'wall-expiry' or raw is not None or now >= stop_at)
                operation = 'OwnedRun.drained'
                if raw is not None and owned.drained():
                    operation = 'OwnedRun.finish'
                    result['raw_timeout_returncode'] = owned.finish()
                    operation = 'OwnedRun.evidence'
                    ownership = owned.evidence()
                    owned = None
                    break
                operation = 'time.sleep'
                time.sleep(0.02)
        except (OSError, ValueError, RuntimeError) as error:
            reason = reason or 'supervisor-error'
            result['supervisor_error'] = {
                'operation': operation, 'type': type(error).__name__, 'errno': getattr(error, 'errno', None),
                'site': guard_exception_site(error),
            }
            identity_refusal = guard_identity_refusal(error, owned)
            if identity_refusal is not None:
                result['supervisor_error']['identity_refusal'] = identity_refusal
        finally:
            if owned is not None:
                reason = reason or 'supervisor-error'
                owned.phase = 'teardown'
                while True:
                    try:
                        owned.discover()
                    except (OSError, ValueError, RuntimeError) as error:
                        owned.note_error('discover', error)
                    try:
                        owned.signal_owned(signal.SIGKILL)
                    except (OSError, ValueError, RuntimeError) as error:
                        owned.note_error('signal', error)
                    try:
                        if owned.raw_exit() is not None and owned.drained():
                            result['raw_timeout_returncode'] = owned.finish()
                            break
                    except (OSError, ValueError, RuntimeError) as error:
                        owned.note_error('finish', error)
                    time.sleep(0.02)
                ownership = owned.evidence()
            if reason is None and requested:
                reason = 'signal-' + signal.Signals(requested[0]).name
        result['ownership'] = ownership
        try:
            result['owned_children_remaining'] = len(children_of(os.getpid()))
        except OSError:
            result['owned_children_remaining'] = None
            reason = reason or 'ownership-unverified'
        result['guard_reason'] = reason
        result.update(directory_peak_sampled_bytes=peak, directory_samples=samples,
                      elapsed_seconds=round(time.monotonic() - started_at, 3), lock_held_at_finalization=True)
        try:
            child = read_small_json(root / 'child-result.json')
            result['raw_exporter_returncode'] = child.get('raw_exporter_returncode')
            errors = ['guard-stopped'] if reason is not None else ['process-exit'] if result['raw_timeout_returncode'] != 0 else child.get('qualification_errors', ['child-result-incomplete'])
            if not errors and result['raw_exporter_returncode'] != 0:
                errors = ['exporter-exit-missing-or-nonzero']
            if not errors:
                final_identities = {name: file_identity(root / name) for name in ('corpus.jsonl', 'corpus.jsonl.receipt.json')}
                if final_identities != child.get('publication_identities'):
                    errors = ['publication-changed-after-census']
            if source_identities() != identities:
                errors = [*errors, 'source-changed-during-attempt']
        except (OSError, ValueError, TypeError, KeyError):
            errors = ['guard-stopped'] if reason is not None else ['missing-or-invalid-child-result']
        result['qualification_errors'] = errors
        result['qualified_corpus'] = mode == 'production' and not errors
        result['synthetic_qualified'] = mode == 'synthetic' and not errors
        raw = result['raw_timeout_returncode']
        code = raw if raw is not None and raw >= 0 else 128 - raw if raw is not None else 70
        if errors and code == 0:
            code = 70
        if errors and (root / 'corpus.jsonl.receipt.json').exists():
            (root / 'corpus.jsonl.receipt.json').replace(root / 'rejected-receipt.json')
        result['wrapper_exit'] = code
        write_json(root / 'guard-result.json', result)
        for number, handler in prior_handlers.items():
            signal.signal(number, handler)
        return code, result


_GUARD_SITE_CODES = (
    (directory_size.__code__, 'directory_size'),
    (read_process_stat.__code__, 'read_process_stat'),
    (process_stat.__code__, 'process_stat'),
    (process_tgid.__code__, 'process_tgid'),
    (children_of.__code__, 'children_of'),
    (OwnedRun.__init__.__code__, 'OwnedRun.__init__'),
    (OwnedRun.note_error.__code__, 'OwnedRun.note_error'),
    (OwnedRun.ended_basis.__code__, 'OwnedRun.ended_basis'),
    (OwnedRun.note_ended.__code__, 'OwnedRun.note_ended'),
    (OwnedRun.note_pending.__code__, 'OwnedRun.note_pending'),
    (OwnedRun.thread_owner.__code__, 'OwnedRun.thread_owner'),
    (OwnedRun.track.__code__, 'OwnedRun.track'),
    (OwnedRun.current.__code__, 'OwnedRun.current'),
    (OwnedRun.reap_adopted.__code__, 'OwnedRun.reap_adopted'),
    (OwnedRun.discover.__code__, 'OwnedRun.discover'),
    (OwnedRun.remaining.__code__, 'OwnedRun.remaining'),
    (OwnedRun.drained.__code__, 'OwnedRun.drained'),
    (OwnedRun.ownership_failed.__code__, 'OwnedRun.ownership_failed'),
    (OwnedRun.raw_exit.__code__, 'OwnedRun.raw_exit'),
    (OwnedRun.signal_owned.__code__, 'OwnedRun.signal_owned'),
    (OwnedRun.evidence.__code__, 'OwnedRun.evidence'),
    (OwnedRun.finish.__code__, 'OwnedRun.finish'),
    (run_attempt.__code__, 'run_attempt'),
)


def main():
    if len(sys.argv) == 5 and sys.argv[1] == '_child':
        return child_main(Path(sys.argv[2]), Path(sys.argv[3]), sys.argv[4])
    parser = argparse.ArgumentParser(description='Render or supervise one fixed, fresh bounded export.')
    subcommands = parser.add_subparsers(dest='command', required=True)
    subcommands.add_parser('render')
    live = subcommands.add_parser('run')
    live.add_argument('--authorized-live-attempt', required=True, action='store_true')
    arguments = parser.parse_args()
    try:
        if arguments.command == 'render':
            rendered = launch_manifest('production', PRODUCTION, VOLUME / 'run.RENDER-ONLY', [DISPATCH], EXPORTER, 'INFRA')
            rendered.update(starts_nothing=True, root_is_render_only=True, sources=source_identities(), lock_path=str(POD_LOCK))
            print(json.dumps(rendered, sort_keys=True, indent=2))
            return 0
        code, outcome = run_attempt(mode='production', envelope=PRODUCTION, root_parent=VOLUME,
                                    lock_path=POD_LOCK, proxy_prefix=[DISPATCH], exporter=EXPORTER, project='INFRA')
        print(json.dumps(outcome, sort_keys=True))
        return code
    except (OSError, ValueError, RuntimeError) as error:
        print(json.dumps({'schema': 1, 'wrapper_exit': 70, 'qualified_corpus': False,
                          'guard_reason': 'supervisor-error', 'error_type': type(error).__name__}, sort_keys=True))
        return 70


if __name__ == '__main__':
    raise SystemExit(main())
