#!/usr/bin/env python3
import dataclasses
import fcntl
import hashlib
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
import time

HERE = Path(__file__).resolve().parent
VOLUME = Path('/legion/scratch/tmp')
POD_LOCK = VOLUME / 'pod.lock'
PYTHON = '/usr/bin/python3'
EXPORTER_SHA = '4ec211e58b8e7368c92f3f240527bfbd799e370d3c12f5d24cc493f35ec97112'
HELPER_SHA = '86012313373d01da10d32f81b40c27ea3251234b727c2999535deccaadd54914'
BODY = b'SYNTHETIC_RESPONSE_BODY_MUST_NOT_PRINT'
PROXY_MARKER = 'SYNTHETIC_PROXY_ENV_MUST_NOT_REACH_CHILD'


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
    if project in ('directory-crossing', 'directory-raced-success', 'wall-term', 'wall-kill'):
        child = subprocess.Popen([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_linger', str(root), 'group-child'],
                                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        wait_for(lambda: (root / 'group-child-ready.json').exists())
        write_json(root / 'group-child-pid.json', {'pid': child.pid})
        if project.startswith('directory-'):
            (root / 'directory-payload').write_bytes(b'x' * (1024 * 1024))
        if project in ('directory-raced-success', 'wall-term'):
            def raced_success(*_):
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

    code, outcome = guard.run_attempt(
        mode='synthetic', envelope=envelope, root_parent=case, lock_path=case / 'attempt.lock',
        proxy_prefix=[PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_proxy'],
        exporter=HERE / 'synthetic-exporter.sh', project=spec['scenario'], admission_probe=admission)
    print(json.dumps(outcome, sort_keys=True))
    return code


def assert_dead(pid):
    if Path('/proc', str(pid)).exists():
        raise AssertionError('owned descendant remains after lock release')


def proof(output):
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
    unrelated = subprocess.Popen([PYTHON, '-B', str(HERE / 'lifecycle_proof.py'), '_linger', str(output), 'unrelated'],
                                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                 start_new_session=True)
    wait_for(lambda: (output / 'unrelated-ready.json').exists())
    good_available = {'memory_free_bytes': 8589934592, 'disk_free_bytes': 16106127360,
                      'memory_basis': 'synthetic fixture; not a pod measurement'}
    cases = [
        ('normal', {}, None),
        ('child-failure', {}, None),
        ('directory-crossing', {'directory_bytes': 524288, 'kill_seconds': 0.3}, None),
        ('directory-raced-success', {'directory_bytes': 524288, 'kill_seconds': 0.3}, None),
        ('wall-term', {'wall_seconds': 3.0, 'kill_seconds': 0.5}, None),
        ('wall-kill', {'wall_seconds': 3.0, 'kill_seconds': 0.5}, None),
        ('memory-limit', {'as_bytes': 134217728}, None),
        ('file-limit', {'file_bytes': 65536}, None),
        ('core-limit', {}, None),
        ('orphan-descendant', {'kill_seconds': 1.0}, None),
        ('admission-memory', {}, {'memory_free_bytes': 8589934591}),
        ('admission-disk', {}, {'disk_free_bytes': 16106127359}),
    ]
    try:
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
                root = Path(outcome['root'])
                if outcome['owned_children_remaining'] != 0 or not outcome['lock_held_at_finalization']:
                    raise AssertionError('finalization preceded descendant teardown')
                with (case / 'attempt.lock').open('a+b') as probe:
                    fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                for pid_file in ('group-child-pid.json', 'detached-pid.json'):
                    if (root / pid_file).exists():
                        assert_dead(json.loads((root / pid_file).read_text())['pid'])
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
                else:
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
                if list(root.glob('core')) or list(root.glob('core.*')):
                    raise AssertionError('zero CORE limit left a core file')
            if unrelated.poll() is not None or (output / 'unrelated-term.json').exists():
                raise AssertionError('guard signalled an unrelated owned control')
            captured = (case / 'stdout.json').read_bytes() + (case / 'stderr.bin').read_bytes()
            if BODY in captured or PROXY_MARKER.encode() in captured:
                raise AssertionError('guard printed a response body or environment marker')
            results.append({'name': name, 'observed_exit': code, 'outcome': outcome, 'status': 'pass'})
        if guard.source_identities() != before:
            raise AssertionError('staged sources changed during the proof')
        write_json(output / 'results.json', {'schema': 1, 'status': 'pass', 'mode': 'synthetic-only',
                   'cases': results, 'source_identities': before, 'private_api_calls': 0,
                   'accepted_exporter_matrix_executed': False, 'unrelated_survived': True})
        print(json.dumps({'status': 'pass', 'cases': len(results), 'results': str(output / 'results.json'),
                          'mode': 'synthetic-only'}, sort_keys=True))
        return 0
    finally:
        if active is not None and active.poll() is None:
            active.send_signal(signal.SIGTERM)
            active.wait(timeout=8)
        if unrelated.poll() is None:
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
    if len(sys.argv) != 3 or sys.argv[1] != '--output':
        print('usage: lifecycle_proof.py --output /legion/scratch/tmp/<fresh-name>', file=sys.stderr)
        return 2
    try:
        return proof(Path(sys.argv[2]))
    except (AssertionError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(json.dumps({'status': 'fail', 'error_type': type(error).__name__, 'error': str(error)}, sort_keys=True))
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
