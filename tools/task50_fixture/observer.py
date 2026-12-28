import hashlib
import json
import os
from pathlib import Path
import select
import socket
import struct
import subprocess
import sys
import time
from urllib.parse import unquote, urlsplit
import zipfile


PACKAGE = '//tools/task50_fixture:'
NORMAL_LABEL = PACKAGE + 'docker_normal_test'
INTERRUPTED_LABELS = {PACKAGE + 'early_failure_test', PACKAGE + 'docker_interrupted_test'}
FAILURE = b'task50 deliberate early assertion failure'
SHUTDOWN = [b'--kill-after=5s', b'30s', b'bazel', b'shutdown']
ENV = ('BEP_DIR', 'GITHUB_WORKSPACE', 'RUNNER_TEMP', 'LEGION_TEST_DOCKER_HOST',
       'LEGION_TEST_NET_CGROUP', 'RUNNER_TRACKING_ID')


def process_start(pid):
    try:
        fields = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
        return int(fields[19]) if fields[0] != 'Z' else None
    except (FileNotFoundError, ProcessLookupError):
        return None


def wait_for(read, seconds, message):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = read()
        if result:
            return result
        time.sleep(0.04)
    raise RuntimeError(message)


def require(value, message):
    if not value:
        raise RuntimeError(message)


class Fixture:
    def __init__(self):
        runner = Path(os.environ['RUNNER_TEMP']).resolve(strict=True)
        self.output = Path(os.environ['BEP_DIR']).resolve(strict=True)
        self.workspace = Path(os.environ['GITHUB_WORKSPACE']).resolve(strict=True)
        self.docker = runner / 'legion-test-docker' / 'docker.sock'
        self.sidecar = self.docker.with_name('task50.sock')
        self.group_name = os.environ['LEGION_TEST_NET_CGROUP']
        self.group = Path('/sys/fs/cgroup' + self.group_name)
        require(self.output == runner / 'bazel-bep', 'unexpected artifact directory')
        require(os.environ['LEGION_TEST_DOCKER_HOST'] == f'unix://{self.docker}', 'unexpected Docker endpoint')
        require(self.group_name.startswith('/') and self.group_name.endswith('/legion-test-net/tests')
                and '..' not in self.group.parts, 'unexpected cgroup')
        self.trace = self.output / 'task50'
        self.trace.mkdir(mode=0o700, exist_ok=True)
        request = json.loads((self.output / 'request.json').read_text())
        labels = set(request['labels'])
        if labels == {NORMAL_LABEL}:
            self.mode = 'normal'
        else:
            require(labels == INTERRUPTED_LABELS, 'receipt does not name the dedicated fixture labels')
            self.mode = 'interrupted'
        require(request['evidence'] == 'target-exit', 'unexpected fixture evidence mode')
        self.request = request

    def event(self, name, **fields):
        entry = json.dumps({'ns': time.monotonic_ns(), 'event': name, **fields}, sort_keys=True) + '\n'
        with (self.trace / 'timeline.jsonl').open('a') as stream:
            stream.write(entry)
            stream.flush()
            os.fsync(stream.fileno())

    def events(self):
        return sorted((json.loads(line) for line in (self.trace / 'timeline.jsonl').read_text().splitlines()
                       if line), key=lambda row: row['ns'])

    def say(self, name):
        return next((row for row in self.events() if row['event'] == name), None)

    def bep(self):
        try:
            with (self.output / 'bep.json').open() as stream:
                for line in stream:
                    if not line.endswith('\n'):
                        break
                    yield json.loads(line)
        except FileNotFoundError:
            return

    def bind(self):
        event = next(self.bep(), {}).get('started', {})
        if not event:
            return None
        require(event['command'] == 'test' and Path(event['workingDirectory']) == self.workspace,
                'unexpected build-event producer')
        logs = Path((self.output / 'testlogs-path').read_text().strip())
        require('execroot' in logs.parts, 'could not identify the Bazel output base')
        base = Path(*logs.parts[:logs.parts.index('execroot')])
        server = int(event['serverPid'])
        started = process_start(server)
        require(started is not None, 'could not sample the build-event server process')
        state = {'uuid': event['uuid'], 'server_pid': server, 'server_start': started, 'output_base': str(base)}
        self.event('invocation', **state)
        return state

    def docker_answers(self):
        if not self.docker.is_socket():
            return False
        try:
            return subprocess.run(['/usr/bin/docker', '--host', f'unix://{self.docker}', 'version',
                                   '--format', '{{.Server.Version}}'], env={'PATH': '/usr/bin:/bin'},
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                  timeout=2, check=False).returncode == 0
        except subprocess.TimeoutExpired:
            return False

    def sample(self, live, actor=None):
        group_exists = self.group.is_dir()
        try:
            members = (self.group / 'cgroup.procs').read_text().split()
        except FileNotFoundError:
            group_exists = False
            members = []
        return {'server_alive': process_start(live['server_pid']) == live['server_start'] if live else None,
                'daemon_alive': process_start(self.daemon_pid) == self.daemon_start,
                'socket_present': self.docker.is_socket(), 'cgroup_present': group_exists,
                'actor_alive': process_start(actor[0]) == actor[1] if actor else None,
                'actor_in_cgroup': str(actor[0]) in members if actor else None}

    def load_daemon(self):
        self.daemon_pid, self.daemon_start = json.loads((self.trace / 'daemon.json').read_text())

    def sample_edge(self, name):
        self.load_daemon()
        actor = self.say('action_started')
        live = self.say('invocation')
        state = self.sample(live, (actor['pid'], actor['start']) if actor else None)
        self.event(name, **state, docker_responding=self.docker_answers(),
                   exit_file=(self.output / 'bazel-exit-code').is_file())
        return state

    def save_first_failure(self, invocation):
        label = PACKAGE + 'early_failure_test'
        for event in self.bep():
            identity = event.get('id', {}).get('testResult', {})
            if identity.get('label') != label:
                continue
            attempt = event['testResult']
            info = attempt.get('executionInfo', {})
            require(attempt.get('status') == 'FAILED' and info.get('strategy') == 'linux-sandbox'
                    and not attempt.get('cachedLocally') and not info.get('cachedRemotely'),
                    'early fixture did not produce a fresh sandbox test failure')
            item, = (entry for entry in attempt['testActionOutput'] if entry['name'] == 'test.log')
            uri = urlsplit(item['uri'])
            require(uri.scheme == 'file' and not uri.netloc and not uri.query and not uri.fragment,
                    'early failure log is not local')
            source = Path(unquote(uri.path)).resolve(strict=True)
            root = Path((self.output / 'testlogs-path').read_text().strip()).resolve(strict=True)
            require(source == root / 'tools/task50_fixture/early_failure_test/test.log',
                    'early failure log is outside the exact test directory')
            with source.open('rb') as stream:
                body = stream.read(131073)
            require(len(body) <= 131072 and FAILURE in body, 'missing the planted test assertion')
            with (self.trace / 'first-failure.log').open('xb') as stream:
                stream.write(body)
                stream.flush()
                os.fsync(stream.fileno())
            self.event('failure_saved', label=label, sha256=hashlib.sha256(body).hexdigest(),
                       uuid=invocation['uuid'], run=identity['run'], shard=identity['shard'],
                       attempt=identity['attempt'], exit_file=(self.output / 'bazel-exit-code').is_file())
            return True
        return False

    def start(self):
        self.daemon_pid = int(self.docker.with_name('dockerd.pid').read_text())
        self.daemon_start = process_start(self.daemon_pid)
        require(self.daemon_start is not None and self.group.is_dir() and self.docker_answers(),
                'isolated Docker and its cgroup were not ready')
        (self.trace / 'daemon.json').write_text(json.dumps([self.daemon_pid, self.daemon_start]))
        self.event('observer_start', mode=self.mode, tested_sha=self.request['tested_sha'],
                   workflow_sha=self.request['workflow_sha'], daemon_pid=self.daemon_pid,
                   daemon_start=self.daemon_start, docker_socket=str(self.docker), cgroup=self.group_name)
        with (self.trace / 'observer.log').open('wb') as log:
            child = subprocess.Popen([sys.executable, __file__, 'watch'], start_new_session=True,
                                     stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
                                     env={key: os.environ[key] for key in ENV if key in os.environ})
        try:
            wait_for(lambda: self.sidecar.is_socket() or child.poll() is not None, 5, 'observer did not start')
            require(child.poll() is None and self.sidecar.is_socket(), 'observer exited before readiness')
        except RuntimeError:
            if child.poll() is None:
                child.terminate()
                child.wait(timeout=3)
            raise

    def shutdown_process(self):
        for path in Path('/proc').iterdir():
            if not path.name.isdigit():
                continue
            try:
                args = (path / 'cmdline').read_bytes().rstrip(b'\0').split(b'\0')
                if Path(os.fsdecode(args[0])).name == 'timeout' and args[1:] == SHUTDOWN:
                    if (path / 'cwd').resolve(strict=True) == self.workspace:
                        return int(path.name)
            except (FileNotFoundError, ProcessLookupError, PermissionError):
                continue
        return None

    def watch(self):
        self.load_daemon()
        live = actor = peer = prior = command = None
        released = False
        failure_saved = self.mode == 'normal'
        next_failure_check = 0
        buffer = b''
        ends = time.monotonic() + 1400
        try:
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as listener:
                listener.bind(str(self.sidecar))
                self.sidecar.chmod(0o600)
                listener.listen(1)
                while not (self.trace / 'stop').exists() and time.monotonic() < ends:
                    if live is None:
                        live = self.bind()
                    if live and not failure_saved and time.monotonic() >= next_failure_check:
                        next_failure_check = time.monotonic() + 0.5
                        try:
                            failure_saved = self.save_first_failure(live)
                        except FileNotFoundError:
                            pass
                    state = self.sample(live, actor)
                    if state != prior:
                        self.event('sample', **state)
                        prior = state
                    if command is None and (self.trace / 'before').exists() and not (self.trace / 'after').exists():
                        command = self.shutdown_process()
                        if command:
                            self.event('shutdown_command', pid=command)
                    if actor is None and select.select([listener], [], [], 0.04)[0]:
                        peer, _ = listener.accept()
                        pid, uid, _ = struct.unpack('3i', peer.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
                        started = process_start(pid)
                        require(uid == os.getuid() and started is not None and
                                Path(f'/proc/{pid}/cgroup').read_text().strip() == f'0::{self.group_name}',
                                'action connection is outside the dedicated cgroup')
                        status = Path(f'/proc/{pid}/status').read_text().splitlines()
                        ids = next(line.split()[1:] for line in status if line.startswith('NSpid:'))
                        require(len(ids) > 1 and ids[0] == str(pid), 'action is outside a nested PID namespace')
                        self.event('action_namespace', pid=pid, sandbox_pid=int(ids[-1]))
                        actor = (pid, started)
                    if peer and not released and (self.trace / 'release').exists():
                        peer.sendall(b'R')
                        released = True
                        self.event('actor_released')
                    if peer and select.select([peer], [], [], 0.04)[0]:
                        data = peer.recv(4096)
                        if not data:
                            peer.close()
                            peer = None
                        buffer += data
                        require(len(buffer) <= 16384, 'oversized action event')
                        while b'\n' in buffer:
                            line, buffer = buffer.split(b'\n', 1)
                            self.action_event(json.loads(line), *actor)
                    elif actor is not None and peer is None:
                        time.sleep(0.04)
        finally:
            if peer:
                peer.close()
            self.sidecar.unlink(missing_ok=True)
            self.event('observer_stopped')
            (self.trace / 'observer-done').touch()

    def action_event(self, data, pid, started):
        name = data.get('event')
        if name == 'action_started':
            require(data.get('mode') == self.mode, 'action mode disagrees with request')
            self.event(name, pid=pid, start=started)
        elif name == 'docker_use':
            docker, write, size = (data.get(key) for key in ('docker_ns', 'write_ns', 'output_bytes'))
            require(all(type(value) is int for value in (docker, write, size)) and
                    0 < docker <= write <= time.monotonic_ns() and 0 < size <= 65536 and
                    data.get('operation') in {'exec', 'rm'}, 'invalid action event')
            self.event(name, pid=pid, docker_ns=docker, write_ns=write, output_bytes=size,
                       operation=data['operation'])
        elif name == 'action_done':
            self.event(name, pid=pid)
        elif name == 'container_started':
            container = data.get('container')
            require(isinstance(container, str) and len(container) == 64 and
                    all(ch in '0123456789abcdef' for ch in container), 'invalid fixture container identity')
            self.event(name, pid=pid, container=container)
        else:
            raise RuntimeError('unknown action event')

    def before(self):
        if self.mode == 'interrupted':
            wait_for(lambda: self.say('failure_saved'), 3, 'no saved early failure before the guard')
        self.sample_edge('before_guard')
        (self.trace / 'before').touch()

    def recover(self):
        (self.trace / 'release').touch()
        wait_for(lambda: self.say('action_done'), 15, 'fixture action did not finish after release')
        actor = self.say('action_started')
        wait_for(lambda: process_start(actor['pid']) != actor['start'], 5, 'fixture action is still alive')
        state = self.sample_edge('before_recovery_shutdown')
        require(state['server_alive'] is True, 'bound server disappeared before the recovery shutdown')
        subprocess.run(['timeout', '--kill-after=5s', '30s', 'bazel', 'shutdown'],
                       cwd=self.workspace, check=True)
        self.event('recovery_shutdown_exited')
        state = self.sample_edge('before_recovery_docker_stop')
        require(state['server_alive'] is False and all(state[key] for key in
                ('daemon_alive', 'socket_present', 'cgroup_present')),
                'recovery did not observe server exit while the Docker resources were still present')
        helper = Path(__file__).resolve().parents[2] / 'bazel/tools/test-docker.sh'
        subprocess.run(['bash', str(helper), 'stop'], cwd=self.workspace, check=True, timeout=45)
        self.sample_edge('recovery_docker_stop_returned')

    def save_action_output(self):
        uses = [row for row in self.events() if row['event'] == 'docker_use']
        label = 'docker_normal_test' if self.mode == 'normal' else 'docker_interrupted_test'
        root = Path((self.output / 'testlogs-path').read_text().strip()).resolve(strict=True)
        directory = root / 'tools/task50_fixture' / label
        source = directory / 'test.outputs/docker-writes.txt'
        if source.is_file():
            require(source.resolve(strict=True).is_relative_to(directory), 'action output escaped testlogs')
            with source.open('rb') as stream:
                body = stream.read(65537)
        else:
            archive = directory / 'test.outputs/outputs.zip'
            require(archive.resolve(strict=True).is_relative_to(directory), 'action archive escaped testlogs')
            with zipfile.ZipFile(archive) as outputs, outputs.open('docker-writes.txt') as stream:
                body = stream.read(65537)
        expected = ''.join(f"{row['docker_ns']} {row['operation']}\n" for row in uses).encode()
        require(body and len(body) <= 65536 and body == expected and len(body) == uses[-1]['output_bytes'],
                'retained action output differs from the witnessed Docker operation and write sequence')
        (self.trace / 'docker-writes.txt').write_bytes(body)
        self.event('action_output_saved', sha256=hashlib.sha256(body).hexdigest(), size=len(body))

    def finish(self):
        errors = []
        try:
            (self.trace / 'after').touch()
            state = self.sample_edge('after_guard')
            if self.mode == 'interrupted':
                refusal = self.say('after_guard')
                refusal_live = all(refusal[key] for key in ('server_alive', 'daemon_alive', 'socket_present',
                                                           'cgroup_present', 'actor_alive', 'actor_in_cgroup',
                                                           'docker_responding'))
                try:
                    require(refusal_live and not refusal['exit_file'],
                            'interrupted guard did not leave all observed resources live with the exit file absent')
                    wait_for(lambda: any(row['event'] == 'docker_use' and row['operation'] == 'exec'
                                         and row['docker_ns'] > refusal['ns'] for row in self.events()),
                             8, 'the live action did not use Docker after refusal')
                finally:
                    if state['actor_alive'] and state['server_alive'] and state['socket_present']:
                        self.recover()
            self.check_order()
            self.save_action_output()
        except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as error:
            errors.append(str(error))
        finally:
            (self.trace / 'stop').touch()
            try:
                wait_for(lambda: (self.trace / 'observer-done').exists(), 3, 'observer did not seal its timeline')
            except RuntimeError as error:
                errors.append(str(error))
            result = {'mode': self.mode, 'errors': errors, 'status': 'UNKNOWN' if errors else 'observed'}
            (self.trace / 'result.json').write_text(json.dumps(result) + '\n')
        if errors:
            raise RuntimeError('; '.join(errors))

    def check_order(self):
        events = self.events()
        by_name = {row['event']: row for row in events if row['event'] != 'sample'}
        require(all(key in by_name for key in ('before_guard', 'after_guard', 'invocation', 'action_done')),
                'missing invocation, action completion, or guard boundaries')
        uses = [row for row in events if row['event'] == 'docker_use']
        require(all(by_name['before_guard'][key] for key in
                    ('server_alive', 'daemon_alive', 'socket_present', 'cgroup_present', 'docker_responding')),
                'the server and isolated Docker resources were not all live before the guard')
        require(uses and uses[-1]['operation'] == 'rm', 'last Docker use and output write are missing')
        last_write = uses[-1]['write_ns']
        begin = by_name['before_guard']['ns']
        resources = ('daemon_alive', 'socket_present', 'cgroup_present')
        terminal = 'recovery_docker_stop_returned' if self.mode == 'interrupted' else 'after_guard'
        require(terminal in by_name and all(by_name[terminal][key] is False for key in
                                            ('server_alive', *resources)),
                'terminal snapshot did not observe complete fixture cleanup')
        if self.mode == 'interrupted':
            require(by_name['before_guard']['actor_alive'] and by_name['before_guard']['actor_in_cgroup'] and
                    'shutdown_command' in by_name and 'failure_saved' in by_name and
                    not by_name['failure_saved']['exit_file'] and by_name['failure_saved']['ns'] < begin and
                    'recovery_docker_stop_returned' in by_name,
                    'missing early failure, live action, guarded shutdown, or fixture recovery observation')
            require(last_write < by_name['before_recovery_shutdown']['ns'] <
                    by_name['before_recovery_docker_stop']['ns'] < by_name[terminal]['ns'],
                    'last write, server shutdown and Docker recovery boundaries are out of order')
        else:
            require(by_name['before_guard']['exit_file'] and last_write < begin and
                    (self.output / 'bazel-exit-code').read_text().strip() == '0',
                    'normal run did not finish successfully before the guard')
            samples = [row for row in events if row['event'] == 'sample' and row['ns'] >= begin]
            server_gone = next((row['ns'] for row in samples if row['server_alive'] is False), None)
            require(server_gone is not None and last_write < server_gone, 'could not order output before server exit')
            require(all(next((row['ns'] for row in samples if row[key] is False), 0) > server_gone
                        for key in resources),
                    'could not order daemon, socket and cgroup cleanup after server exit')


if __name__ == '__main__':
    command, = sys.argv[1:]
    fixture = Fixture()
    if command not in {'start', 'watch', 'before', 'finish'}:
        raise ValueError(f'unknown observer command: {command}')
    getattr(fixture, command)()
