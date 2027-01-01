"""server187.py <recorded searches, not read> <folder> [is=18.7 [db=<database>]] [stands=yes]: PostgreSQL 18.7 in the place of the image's 18.6, for the restored server of this Job.
18.6 forgets, when one partition is left, that a function has forbidden the index scan (upstream commit 718f281672a9, in 18.7); production runs 18.7.
Without an option it fetches PostgreSQL's own package for the same system, checks it by its hash, and puts its programs and libraries over the image's; the next start of the server runs them.
The old files stay beside them, and where they are is written beside the folder. Exit 1: the files were not put there, and the trial stops.
is=18.7: says whether the server that runs now is that version, and the versions of its extensions in that database. Exit 1: it is not.
stands=yes: if no server answers, the old files are put back, so that the next start runs what ran before. Exit 0 always."""
import hashlib, io, os, subprocess, sys, tarfile, urllib.parse as U, urllib.request
opt = dict(a.split('=', 1) for a in sys.argv[3:]); base = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DSN = U.urlunsplit(base._replace(path='/postgres'))
def stop(why): print('REFUSED:', why); sys.exit(1)
q = lambda s: subprocess.run(['psql', DSN, '-XqAt', '-v', 'ON_ERROR_STOP=1', '-c', s], capture_output=True, text=True).stdout.strip()
runs = q('show server_version').split(' ')[0]; print('THE SERVER RUNS', runs or 'nothing: no server answers', flush=True); NOTE = os.path.join(os.path.dirname(os.path.abspath(sys.argv[2])), 'server187-root.txt')
def back(root, old):
    n = 0
    for folder, _, files in os.walk(old):
        for name in files: kept = os.path.join(folder, name); to = root + kept[len(old):]; os.link(kept, to + '.back'); os.replace(to + '.back', to); n += 1
    return n
if 'is' in opt:
    if 'db' in opt: print('EXTENSIONS in', opt['db'] + ':', subprocess.run(['psql', U.urlunsplit(base._replace(path='/' + opt['db'])), '-XqAt', '-F', ' ', '-c', "select string_agg(extname || ' ' || extversion, ', ' order by extname) from pg_extension"], capture_output=True, text=True).stdout.strip())
    sys.exit(0 if runs == opt['is'] else 1)
if 'stands' in opt:
    if runs: print('NOTHING TO DO'); sys.exit(0)
    if not os.path.exists(NOTE): print('NO SERVER ANSWERS, and no files were put here, so nothing is put back'); sys.exit(0)
    root, old = open(NOTE).read().split('\n')[:2]; print('NO SERVER ANSWERS: put back', back(root, old), 'files of', old.rsplit('-', 1)[-1]); os.rename(NOTE, NOTE + '.undone'); sys.exit(0)
if runs != '18.6': stop('the server does not run 18.6')
HASH = 'd95ffa509ffa677e20adb5c3adc23b3ee8e72e611e8ee158457c4f6155d8b397'; NAME = 'postgresql-18_18.7-1.pgdg12+5_amd64.deb'; got = None
words = open('/proc/' + open(os.path.join(q('show data_directory'), 'postmaster.pid')).readline().strip() + '/cmdline').read().split('\0')
at = [i for i, w in enumerate(words) if w.endswith('/usr/lib/postgresql/18/bin/postgres')]
if len(at) != 1: stop('the running server names its program in another way')
program = words[at[0]]; root = program[:-len('/usr/lib/postgresql/18/bin/postgres')]; loader = words[:at[0]]
if not root or not loader: stop('the program is not one of the unpacked image')
for host in ('apt.postgresql.org', 'apt-archive.postgresql.org'):
    try: got = urllib.request.urlopen(f'https://{host}/pub/repos/apt/pool/main/p/postgresql-18/{NAME}', timeout=90).read(); print('FETCHED', len(got), 'bytes from', host); break
    except Exception as e: print('NOT FETCHED from', host, type(e).__name__, str(e)[:120])
if got is None: stop('no server gives the package')
if hashlib.sha256(got).hexdigest() != HASH: stop('the package has another hash')
i, data = 8, None
while i < len(got):
    name, size = got[i:i + 16].decode().strip().rstrip('/'), int(got[i + 48:i + 58])
    if name.startswith('data.tar'): data = got[i + 60:i + 60 + size]
    i += 60 + size + (size & 1)
if data is None: stop('the package holds no files')
put = 0; old = root + '/was-' + runs; open(NOTE, 'w').write(root + '\n' + old + '\n'); pack = tarfile.open(fileobj=io.BytesIO(data))
for m in pack.getmembers():
    path = m.name.removeprefix('.')
    if not m.isfile() or not path.startswith(('/usr/lib/postgresql/18/bin/', '/usr/lib/postgresql/18/lib/')) or '..' in path or '/bitcode/' in path: continue
    to, kept = root + path, old + path; os.makedirs(os.path.dirname(to), exist_ok=True); os.makedirs(os.path.dirname(kept), exist_ok=True)
    if os.path.exists(to) and not os.path.exists(kept): os.link(to, kept)
    with open(to + '.new', 'wb') as f: f.write(pack.extractfile(m).read())
    os.chmod(to + '.new', m.mode & 0o755); os.replace(to + '.new', to); put += 1
says = subprocess.run(loader + [program, '--version'], capture_output=True, text=True); print('PUT', put, 'files; the program says', (says.stdout or says.stderr).strip()[:200])
if '18.7' not in says.stdout: back(root, old); os.rename(NOTE, NOTE + '.undone'); stop('the program in its place is not 18.7; the files of ' + runs + ' stand there again')
