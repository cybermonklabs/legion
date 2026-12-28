import json
import os
from pathlib import Path
import select
import socket
import subprocess
import sys
import time


REPLY = 'task50-docker-exec'
FAILURE = 'task50 deliberate early assertion failure'


def send(peer, event, **fields):
    peer.sendall((json.dumps({'event': event, **fields}) + '\n').encode())


def fail_early(directory):
    with (directory / 'first-failure.txt').open('w') as output:
        output.write(f'{time.monotonic_ns()} {FAILURE}\n')
        output.flush()
        os.fsync(output.fileno())
    raise AssertionError(FAILURE)


def record_use(peer, output, operation, docker_ns):
    output.write(f'{docker_ns} {operation}\n')
    output.flush()
    os.fsync(output.fileno())
    send(peer, 'docker_use', operation=operation, docker_ns=docker_ns,
         write_ns=time.monotonic_ns(), output_bytes=output.tell())


def run_action(mode, directory):
    endpoint = os.environ['LEGION_TEST_DOCKER_HOST']
    if not endpoint.startswith('unix:///') or not endpoint.endswith('/legion-test-docker/docker.sock'):
        raise ValueError('expected the isolated test Docker endpoint')
    path = Path(endpoint.removeprefix('unix://'))
    group = os.environ['LEGION_TEST_NET_CGROUP']
    if not group.endswith('/legion-test-net/tests') or not group.startswith('/'):
        raise ValueError('expected the isolated test control group')
    actual_group = Path('/proc/self/cgroup').read_text().strip()
    if actual_group != f'0::{group}':
        raise ValueError(f'the fixture is not in the test control group: {actual_group}')

    def docker(*args):
        return subprocess.run(
            ['/usr/bin/docker', '--host', endpoint, *args], text=True, capture_output=True,
            check=True, timeout=12,
        ).stdout.strip()

    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as peer:
        peer.settimeout(5)
        peer.connect(str(path.with_name('task50.sock')))
        send(peer, 'action_started', mode=mode)
        container = docker('run', '--detach', '--pull=never', '--network=none',
                           os.environ['TASK50_IMAGE'], '/bin/sleep', '4200')
        send(peer, 'container_started', container=container)
        with (directory / 'docker-writes.txt').open('w') as output:
            count = 0
            try:
                while True:
                    if docker('exec', container, '/bin/echo', REPLY) != REPLY:
                        raise ValueError('unexpected response from the isolated test container')
                    record_use(peer, output, 'exec', time.monotonic_ns())
                    count += 1
                    if mode == 'normal' and count == 3:
                        break
                    if select.select([peer], [], [], 1 if mode == 'normal' else 3)[0]:
                        if peer.recv(1) != b'R':
                            raise ValueError('fixture observer closed before release')
                        break
            finally:
                if docker('rm', '--force', container) != container:
                    raise ValueError('isolated daemon did not remove the owned fixture container')
                record_use(peer, output, 'rm', time.monotonic_ns())
        send(peer, 'action_done')


if __name__ == '__main__':
    mode, = sys.argv[1:]
    directory = Path(os.environ['TEST_UNDECLARED_OUTPUTS_DIR'])
    if mode == 'failure':
        fail_early(directory)
    if mode not in {'normal', 'interrupted'}:
        raise ValueError(f'unsupported fixture mode: {mode}')
    run_action(mode, directory)
