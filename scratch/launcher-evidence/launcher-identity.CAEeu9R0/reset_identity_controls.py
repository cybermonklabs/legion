import argparse
import ctypes
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parent
PGBIN = Path('/work/.tmp/launcher-cut4.hIYbSr/l1/run/pg/bin')


def child_holding(path):
    process = subprocess.Popen(['sleep', '180'], cwd=path)
    assert os.path.samefile(path, f'/proc/{process.pid}/cwd')
    assert os.readlink('/proc/self/ns/mnt') == os.readlink(f'/proc/{process.pid}/ns/mnt')
    return process


def free_port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def postgres(*args, check=True):
    binary, *rest = args
    return subprocess.run([str(PGBIN / binary), *map(str, rest)], check=check, text=True,
                          capture_output=True, timeout=40)


def wrong_server(script, root):
    real = root / 'real'
    fresh = not (root / 'data/PG_VERSION').is_file()
    if fresh:
        (real / 'nested').mkdir(parents=True)
    link = root / 'link'
    if fresh:
        link.symlink_to(real / 'nested')
    alias = str(link) + '/..'
    assert os.path.samefile(alias, real) and not os.path.samefile(alias, root)
    template = root / 'data'
    if fresh:
        postgres('initdb', '-D', template, '--no-sync', '--no-locale', '--auth=trust')
    servers = []
    try:
        for parent in (real, root):
            data, sockets = parent / 'data', parent / 'sockets'
            sockets.mkdir(exist_ok=True)
            if fresh and data != template:
                subprocess.run(['/usr/bin/cp', '-a', '--reflink=auto', template, data], check=True, timeout=80)
            assert (data / 'PG_VERSION').read_text().strip() == '18' and not (data / 'postmaster.pid').exists(), data
            port = free_port()
            assert port not in {pair[1] for pair in servers}
            postgres('pg_ctl', '-D', data, '-l', parent / 'postgres.log', '-o',
                     f'-p {port} -k {sockets} -c listen_addresses=127.0.0.1', '-w', 'start')
            servers.append((data, port))
        (target, port), (sibling, other_port) = servers
        assert os.path.samefile(target / 'postmaster.pid', alias + '/data/postmaster.pid')
        assert not os.path.samefile(sibling / 'postmaster.pid', target / 'postmaster.pid')

        def alive(server_port):
            result = postgres('psql', '-X', '-Aqt', '-h', '127.0.0.1', '-p', server_port, '-d', 'postgres',
                              '-c', 'select 1', check=False)
            return result.returncode == 0 and result.stdout.strip() == '1'

        assert alive(port) and alive(other_port)
        with child_holding(target) as holder:
            try:
                env = dict(os.environ, PGBIN=str(PGBIN), LEGION_TESTPG_DIR=alias,
                           LEGION_TEST_PG_DSN=f'postgres://legion_test@127.0.0.1:{port}/postgres')
                start = time.monotonic()
                result = subprocess.run([str(script), 'reset'], env=env, cwd=root, capture_output=True,
                                        text=True, timeout=125)
                elapsed = time.monotonic() - start
                assert result.returncode == 1 and 'still runs in' in result.stderr, result
                assert holder.poll() is None and os.path.samefile(target, f'/proc/{holder.pid}/cwd')
                assert not (target.parent / 'data.reset').exists()
                print(json.dumps({'case': 'wrong-server', 'packing': 'alone', 'seconds': elapsed,
                                  'requested_sql': alive(port), 'sibling_sql': alive(other_port),
                                  'requested_log': (target.parent / 'postgres.log').read_text().splitlines()[-5:],
                                  'sibling_log': (sibling.parent / 'postgres.log').read_text().splitlines()[-5:]}), flush=True)
                assert alive(other_port) and not alive(port), 'reset must stop only the requested server'
            finally:
                holder.terminate()
    finally:
        for data, _ in servers:
            postgres('pg_ctl', '-D', data, '-m', 'immediate', '-w', 'stop', check=False)


def bind_holder(script, root):
    real, bound = root / 'real', root / 'bound'
    bound.mkdir()
    (real / 'data').mkdir(parents=True)
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.mount(os.fsencode(real), os.fsencode(bound), None, 4096, None):
        raise SystemExit('bind mount failed: ' + os.strerror(ctypes.get_errno()))
    try:
        paths = (real / 'data', bound / 'data')
        assert os.path.samefile(*paths) and paths[0].resolve() != paths[1].resolve()
        source = script.read_text().rsplit('\ncase ${1:-} in', 1)
        assert len(source) == 2
        results = []
        for target, alias in (paths, paths[::-1]):
            with child_holding(alias) as holder:
                try:
                    probe = 'if holders "$1"; then printf "%s\\n" "$holder"; else printf "none\\n"; fi'
                    run = subprocess.run(['/bin/dash', '-c', source[0] + probe, 'probe', str(target)], cwd=root,
                                         capture_output=True, text=True, check=True, timeout=12)
                    output = run.stdout.strip()
                    print(json.dumps({'case': 'bind-holder', 'packing': 'alone', 'target': str(target),
                                      'cwd': os.readlink(f'/proc/{holder.pid}/cwd'), 'holder': holder.pid,
                                      'device': target.stat().st_dev, 'inode': target.stat().st_ino,
                                      'result': output}), flush=True)
                    results.append(output == str(holder.pid))
                finally:
                    holder.terminate()
        assert results == [True, True], 'holder scan lost the process on the same directory inode'
    finally:
        assert libc.umount2(os.fsencode(bound), 0) == 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('case', choices=('wrong-server', 'bind-holder'))
    parser.add_argument('script', type=Path)
    parser.add_argument('--fixture', type=Path)
    args = parser.parse_args()
    print('load', Path('/proc/loadavg').read_text().split()[0], flush=True)
    if args.fixture is not None:
        assert args.case == 'wrong-server' and args.fixture.parent.resolve() == ROOT
        wrong_server(args.script.resolve(), args.fixture)
        return
    with tempfile.TemporaryDirectory(dir=ROOT, prefix=f'{args.case}-') as scratch:
        action = wrong_server if args.case == 'wrong-server' else bind_holder
        action(args.script.resolve(), Path(scratch))


if __name__ == '__main__':
    main()
