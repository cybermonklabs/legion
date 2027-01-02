"""readers.py <recorded searches, not read> <folder> is=<n> | set=<n>: how many helpers read ahead for all connections of this server (io_workers).
Production has 3, and so has the restored server. set=<n> changes the number by a reload and waits until that many run; set=3 takes the change back.
is=<n> says what runs, and ends 1 when it is another number, so that no later measurement runs with another one unseen."""
import os, subprocess, sys, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); base = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DSN = U.urlunsplit(base._replace(path='/postgres'))
def q(s):
    r = subprocess.run(['psql', DSN, '-XqAt', '-v', 'ON_ERROR_STOP=1', '-c', s], capture_output=True, text=True)
    if r.returncode: print('THE SERVER REFUSES:', r.stderr.strip()[:200]); sys.exit(1)
    return r.stdout.strip()
def runs(): return int(q("select count(*) from pg_stat_activity where backend_type = 'io worker'"))
want = int(opt.get('set', opt.get('is', 3)))
if 'set' in opt:
    q('alter system reset io_workers' if want == 3 else f'alter system set io_workers = {want}'); q('select pg_reload_conf()')
    for _ in range(40):
        if runs() == want: break
        time.sleep(0.5)
have = q('show io_workers'); n = runs(); print('READERS: io_method', q('show io_method') + ', io_workers', have + ', of them running', n, '' if have == str(want) and n == want else f'AND NOT {want}'); sys.exit(0 if have == str(want) and n == want else 1)
