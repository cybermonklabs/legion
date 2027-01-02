import contextlib
import datetime
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import socketserver
import subprocess
import sys
import threading
import time
from urllib.parse import urlsplit


OLD_REVISION = 'f7705423a455c87742034d80b5b62f0f02a56b96'
CURRENT_REVISION = '399f783af661eb4ec9d5489793411b889cd3bcde'
REPOSITORY = 'ghcr.io/cybermonklabs/legion-worker'
OLD_IMAGE = REPOSITORY + '@sha256:c3e431e883cda1244aec8c1213fb7fda0b9b284bf8403f5c320a63b1ba317d83'
SHIM = '/opt/legion/bin/legion'
OMP = '/opt/omp/bin/omp'
PLUGINS = ('--extension', '/opt/legion/pi-envoy', '--extension', '/opt/legion/pi-legion')
PORTS = '/run/wake-ports'
HOST_PATH = '/usr/local/bin:/usr/bin:/bin'
WORKER_PATH = '/opt/legion/bin:/opt/omp/bin:/opt/node/bin:' + HOST_PATH


def docker(config, *args, check=True):
    return subprocess.run(
        ['docker', '--config', str(config), '-H', 'unix:///var/run/docker.sock', *args],
        check=check, capture_output=True, text=True, env={'PATH': HOST_PATH}, timeout=15,
    ).stdout.strip()


def selected_image(config, profile):
    if profile == 'older-plugin' or os.environ.get('LEGION_E2E_WAKE_IMAGE_REHEARSAL') == '1':
        image, revision = OLD_IMAGE, OLD_REVISION
    else:
        image, revision = os.environ.get('LEGION_E2E_WAKE_CURRENT_IMAGE', ''), CURRENT_REVISION
    if not re.fullmatch(re.escape(REPOSITORY) + r'@sha256:[0-9a-f]{64}', image):
        raise ValueError(f'expected the verified immutable worker reference for {revision}')
    (metadata,) = json.loads(docker(config, 'image', 'inspect', image))
    if image not in metadata['RepoDigests'] or metadata['Config']['Labels'].get('org.opencontainers.image.revision') != revision:
        raise ValueError(f'{image} does not identify the cached worker of {revision}')
    return image, revision, metadata['Id']


def pump(source, target):
    try:
        with source.makefile('rb', buffering=0) as reader, target.makefile('wb', buffering=0) as writer:
            shutil.copyfileobj(reader, writer)
    except OSError:
        pass
    finally:
        with contextlib.suppress(OSError):
            target.shutdown(socket.SHUT_WR)


class Relay(socketserver.BaseRequestHandler):
    def handle(self):
        with self.server.upstream() as upstream:
            outgoing = threading.Thread(target=pump, args=(self.request, upstream), daemon=True)
            outgoing.start()
            pump(upstream, self.request)
            outgoing.join()


class UnixRelay(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True


class TCPRelay(socketserver.ThreadingTCPServer):
    daemon_threads = True
    allow_reuse_address = True


def serve(server):
    threading.Thread(target=server.serve_forever, daemon=True).start()


def unix_client(path):
    conn = socket.socket(socket.AF_UNIX)
    try:
        conn.connect(path)
    except OSError:
        conn.close()
        raise
    return conn


def inside(argv):
    servers = []
    for name in os.listdir(PORTS):
        host, port = name.rsplit(':', 1)
        server = TCPRelay((host, int(port)), Relay)
        server.upstream = lambda name=name: unix_client(f'{PORTS}/{name}')
        servers.append(server)
    if servers and os.fork() == 0:
        for server in servers:
            serve(server)
        signal.pause()
        os._exit(0)
    for server in servers:
        server.server_close()
    os.execv(argv[0], argv)


def ports(urls):
    result = set()
    for url in filter(None, urls):
        endpoint = urlsplit(url)
        try:
            address = ipaddress.IPv4Address(endpoint.hostname)
        except ipaddress.AddressValueError:
            raise ValueError(f'worker endpoint is not an explicit IPv4 loopback address: {endpoint.hostname}') from None
        if not address.is_loopback or not endpoint.port:
            raise ValueError(f'worker endpoint is not an explicit IPv4 loopback address: {endpoint.hostname}')
        result.add((str(address), endpoint.port))
    return sorted(result)


def inspect_worker(config, container, image, revision, image_id, argv):
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        (metadata,) = json.loads(docker(config, 'inspect', container))
        state = metadata['State']
        if metadata['Image'] != image_id or metadata['Config']['Image'] != image:
            raise ValueError(f'{container} image contradicts the selected digest {image}')
        if not state['Running'] or not state['Pid']:
            raise RuntimeError(f'{container} exited before its packaged shim was observed')
        init = state['Pid']
        children = Path(f'/proc/{init}/task/{init}/children')
        try:
            candidates = children.read_text().split()
        except FileNotFoundError:
            candidates = docker(config, 'top', container, '-o', 'pid').splitlines()[1:]
        for child in candidates:
            child = child.strip()
            if not child.isdecimal() or int(child) == init:
                continue
            proc = Path('/proc', child)
            try:
                if (proc / 'cmdline').read_bytes().split(b'\0')[:-1] != [os.fsencode(arg) for arg in argv]:
                    continue
                stat = (proc / 'stat').read_text().rsplit(') ', 1)[1].split()
            except FileNotFoundError:
                continue
            if int(stat[1]) != init:
                continue
            ticks = int(stat[19])
            tick_hz = os.sysconf('SC_CLK_TCK')
            # Use the upper edge of the kernel tick for a conservative first-work comparison.
            boot_wall = time.time_ns() - time.clock_gettime_ns(time.CLOCK_BOOTTIME)
            started = (boot_wall + (ticks + 1) * 10**9 // tick_hz) / 10**9
            return dict(container=container, init_pid=init, pid=int(child), start_ticks=ticks,
                        image=image, revision=revision, image_id=image_id, docker_started_at=state['StartedAt'],
                        started_at=datetime.datetime.fromtimestamp(started, datetime.timezone.utc).isoformat(),
                        shim=SHIM, omp=OMP)
        time.sleep(0.02)
    raise RuntimeError(f'could not find the packaged shim under Docker init for {container}')


def launch(run_dir, plan_path):
    plan = json.loads(plan_path.read_text())
    environment = plan['environment']
    profile = environment['OMP_PROFILE']
    config = run_dir / 'docker-config'
    config.mkdir(mode=0o700)
    image, revision, image_id = selected_image(config, profile)
    scratch_home = Path(plan['role_home'])
    profile_dir = scratch_home / '.omp' / 'profiles' / profile / 'agent'
    profile_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    source = Path(environment['HOME']) / '.omp' / 'profiles' / profile / 'agent'
    for name in ('config.yml', 'models.yml'):
        shutil.copyfile(source / name, profile_dir / name)
    natives = scratch_home / '.omp' / 'natives'
    if not natives.is_symlink():
        natives.symlink_to('/home/legion/.omp/natives')
    environment.update(HOME=str(scratch_home), PATH=WORKER_PATH, PI_SHELL_PREFIX='')
    env_file = run_dir / 'worker.env'
    with os.fdopen(os.open(env_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'w') as out:
        for name, value in environment.items():
            if '\n' in value or '\r' in value:
                raise ValueError(f'worker environment variable {name} spans several lines')
            print(f'{name}={value}', file=out)
    argv = plan['argv']
    split = argv.index('--')
    argv = [SHIM, *argv[1:split+1], OMP, *PLUGINS, *argv[split+2:]]
    args = ['--pull=never', '--init', '--network=none', '--security-opt=no-new-privileges',
            '--cap-drop=ALL', '--user', f'{os.getuid()}:{os.getgid()}', '--env-file', str(env_file),
            '--workdir', plan['work_dir'], '--entrypoint', '/usr/bin/python3',
            '--name', plan['name'], '--label', 'purpose=legion-archived-wake-release-adapter']

    def mount(src, dest, read_only):
        if not Path(src).is_absolute() or ',' in src or ',' in dest:
            raise ValueError('invalid bind mount path')
        args.extend(('--mount', f'type=bind,source={src},destination={dest}' + (',readonly' if read_only else '')))

    for path in plan['read_only']:
        mount(path, path, True)
    for path in {*plan['read_write'], str(scratch_home)}:
        mount(path, path, False)
    mount(__file__, '/run/wake-worker.py', True)
    relay_dir = run_dir / 'ports'
    relay_dir.mkdir(mode=0o700)
    mount(str(relay_dir), PORTS, True)
    with contextlib.ExitStack() as stack:
        directory = os.open(relay_dir, os.O_DIRECTORY)
        stack.callback(os.close, directory)
        for host, port in ports(plan['urls']):
            path = f'/proc/self/fd/{directory}/{host}:{port}'
            server = stack.enter_context(UnixRelay(path, Relay))
            server.upstream = lambda host=host, port=port: socket.create_connection((host, port))
            serve(server)
        try:
            container = docker(config, 'create', *args, image, '/run/wake-worker.py', 'inside', *argv)
        finally:
            env_file.unlink()
        stack.callback(docker, config, 'container', 'rm', '-f', container, check=False)
        (run_dir / 'container').write_text(container + '\n')
        docker(config, 'start', container)
        info = inspect_worker(config, container, image, revision, image_id, argv)
        pending = run_dir / 'identity.tmp'
        pending.write_text(json.dumps(info) + '\n')
        pending.rename(run_dir / 'identity.json')
        log = subprocess.Popen(['docker', '--config', str(config), '-H', 'unix:///var/run/docker.sock',
                                'logs', '--follow', container], env={'PATH': HOST_PATH})
        try:
            log.wait()
        finally:
            if log.poll() is None:
                log.terminate()
                log.wait(timeout=5)
        if log.returncode:
            raise RuntimeError(f'docker logs failed for {container}: {log.returncode}')


def interrupted(signum, _frame):
    raise SystemExit(128 + signum)


if __name__ == '__main__':
    mode, *args = sys.argv[1:]
    if mode == 'inside':
        inside(args)
    elif mode == 'signal':
        run = Path(args[0])
        container = (run / 'container').read_text().strip()
        if not re.fullmatch(r'[0-9a-f]{64}', container) or args[1] not in ('TERM', 'KILL'):
            raise ValueError('invalid owned container ID or signal')
        docker(run / 'docker-config', 'kill', '--signal', args[1], container)
    elif mode == 'launch':
        for sig in (signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, interrupted)
        os.umask(0o077)
        try:
            launch(Path(args[0]), Path(args[1]))
        except subprocess.CalledProcessError as failure:
            sys.exit(failure.stderr.strip())
    else:
        sys.exit('expected inside, signal or launch')
