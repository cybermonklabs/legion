import json
import os
from pathlib import Path
import runpy
import shlex
import signal
import subprocess
import sys
import tempfile
import time
from urllib.parse import quote

ROOT = Path(__file__).resolve().parent
previous = runpy.run_path(str(ROOT / 'reset_identity_controls.py'))
PGBIN = previous['PGBIN']
postgres = previous['postgres']
free_port = previous['free_port']
FIXTURE = ROOT / 'wrong-server-ngyfpdsj' / 'data'


def socket_alias(script):
    with tempfile.TemporaryDirectory(prefix='sock-', dir=ROOT) as name:
        root = Path(name)
        physical = root / ('d' * 100)
        physical.mkdir()
        alias = root / 'short'
        alias.symlink_to(physical, target_is_directory=True)
        data = physical / 'data'
        assert (FIXTURE / 'PG_VERSION').read_text().strip() == '18'
        assert not (FIXTURE / 'postmaster.pid').exists()
        subprocess.run(['/usr/bin/cp', '-a', '--reflink=auto', FIXTURE, data], check=True, timeout=85)
        port = free_port()
        path = f'.s.PGSQL.{port}'
        assert len(os.fsencode(alias / 'sockets' / path)) < 108
        assert len(os.fsencode(physical / 'sockets' / path)) >= 108
        dsn = f'postgres://legion_test@/postgres?host={quote(str(alias / "sockets"), safe="")}&port={port}'
        env = dict(os.environ, PGBIN=str(PGBIN), LEGION_TESTPG_DIR=str(alias), LEGION_TEST_PG_DSN=dsn)
        start = time.monotonic()
        try:
            result = subprocess.run([str(script), 'ensure'], env=env, cwd=root, capture_output=True,
                                    text=True, timeout=95)
            query = postgres('psql', '-X', '-Aqt', dsn, '-c', 'select 1', check=False)
            log = (physical / 'server.log').read_text().splitlines()
            print(json.dumps({'case': 'socket-alias', 'packing': 'alone', 'seconds': time.monotonic() - start,
                              'socket_bytes': len(os.fsencode(alias / 'sockets' / path)),
                              'physical_socket_bytes': len(os.fsencode(physical / 'sockets' / path)),
                              'ensure': result.returncode, 'sql': query.stdout.strip(),
                              'stderr': result.stderr, 'log': log[-15:]}), flush=True)
            passed = result.returncode == 0 and query.returncode == 0 and query.stdout.strip() == '1'
            assert passed or any('Unix-domain socket path' in line and 'too long' in line for line in log), log[-15:]
            return passed
        finally:
            if (data / 'postmaster.pid').exists():
                postgres('pg_ctl', '-D', data, '-m', 'immediate', '-w', 'stop')


def metadata_stall(script):
    source, _ = script.read_text().rsplit('\ncase ${1:-} in', 1)
    probe = source + '\nif holders "$1"; then printf "%s\\n" "$holder"; else printf "none\\n"; fi\n'
    with tempfile.TemporaryDirectory(prefix='stat-stall-', dir=ROOT) as name:
        root = Path(name)
        target = root / 'target'
        target.mkdir()
        with subprocess.Popen(['sleep', '45'], cwd=root) as child:
            try:
                assert not os.path.samefile(target, f'/proc/{child.pid}/cwd')
                entered = root / 'entered'
                trap_stat = root / 'stat'
                trap_stat.write_text('#!/usr/bin/python3\nimport os, signal, sys, time\n'
                                     f'if "/proc/{child.pid}/cwd" in sys.argv:\n'
                                     '    signal.signal(signal.SIGTERM, signal.SIG_IGN)\n'
                                     f'    open({str(entered)!r}, "w").close()\n'
                                     '    time.sleep(40)\n'
                                     'os.execv("/usr/bin/stat", ["stat", *sys.argv[1:]])\n')
                trap_stat.chmod(0o700)
                args = ['/bin/dash', '-c', probe, 'probe', str(target)]
                control = subprocess.run(args, text=True, capture_output=True, timeout=8, cwd=root)
                assert control.returncode == 0 and control.stdout.strip() == 'none', control
                env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}')
                start = time.monotonic()
                with subprocess.Popen(args, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                      cwd=root, start_new_session=True) as process:
                    try:
                        output, error = process.communicate(timeout=12)
                        assert process.returncode == 0, (output, error)
                    except subprocess.TimeoutExpired:
                        os.killpg(process.pid, signal.SIGKILL)
                        process.communicate(timeout=5)
                        output, error = 'outer timeout', ''
                elapsed = time.monotonic() - start
                assert entered.is_file() and child.poll() is None
                print(json.dumps({'case': 'metadata-stall', 'packing': 'alone', 'seconds': elapsed,
                                  'result': output.strip(), 'stderr': error.strip()}), flush=True)
                return 'unknown (the scan of /proc read ' in output
            finally:
                child.terminate()


if __name__ == '__main__':
    function, script = sys.argv[1:]
    assert {'socket-alias': socket_alias, 'metadata-stall': metadata_stall}[function](Path(script).resolve()), function
