# run.py --shares N [--seeds N] [--sets A,B] [--tests 883|d8] [--kinds] [--minutes N] [--binary FILE] [--build] [--out DIR]
# builds the runs of this tree and plays them in N shares, as many as the job has processors: a container sees those of its
# whole host. A set is drawn, more or beside, with -late for a host whose call returns after its word. Each seed is
# accounted for: played, or skipped with its reason. The last line is RUNS_DONE complete, or what is missing. --build stops
# after the build, whose file is play.test in DIR.
import argparse, collections, concurrent.futures, glob, os, subprocess, sys, tempfile, time
here = os.path.dirname(os.path.abspath(__file__)); root = os.path.abspath(os.path.join(here, '../..'))
p = argparse.ArgumentParser(); p.add_argument('--seeds', type=int, default=40000); p.add_argument('--shares', type=int, required=True)
p.add_argument('--sets', default='beside'); p.add_argument('--tests', action='append', default=[]); p.add_argument('--kinds', action='store_true'); p.add_argument('--minutes', type=int, default=60)
p.add_argument('--binary'); p.add_argument('--build', action='store_true'); p.add_argument('--out'); a = p.parse_args()
out = a.out or tempfile.mkdtemp(prefix='runs-'); os.makedirs(out, exist_ok=True); binary, bad = a.binary and os.path.abspath(a.binary), []
if not binary:
    if not os.path.isdir(os.path.join(root, 'nativeclient')): sys.exit(f'RUNS_DONE nothing is built: there is no nativeclient in {root}')
    binary = os.path.join(out, 'play.test'); r = subprocess.run(['go', 'test', '-c', '-vet=off', '-o', binary, './nativeclient'], cwd=root); print('BUILD', r.returncode, flush=True)
    if r.returncode: sys.exit('RUNS_DONE nothing is built')
    if a.build: sys.exit()
def play(name, **env):
    log = os.path.join(out, name + '.log')
    with open(log, 'w') as to:
        r = subprocess.run([binary, '-test.run', env.pop('test', '^TestCluster$'), '-test.timeout', f'{a.minutes}m'], stdout=to, stderr=subprocess.STDOUT,
            env={**os.environ, 'GOMAXPROCS': '1', 'GOGC': '400', 'RUNS': os.path.join(here, 'runs.json'), 'FORM': os.environ.get('FORM') or open(os.path.join(here, 'form.txt')).read().strip(), 'OUT': os.path.join(out, name), **env})
    return r.returncode, open(log, errors='replace').read().rstrip('\n').split('\n')
code, lines = play('scripts', test='^TestPlay$', PLAY='scripts', VERDICTS=os.path.join(out, 'scripts.tsv')); print('SCRIPTS', *[l for l in lines if l.startswith('scripts:')], 'last line', lines[-1])
if code: bad.append('scripts')
for l in open(os.path.join(out, 'scripts.tsv')):
    if l.split('\t')[1].startswith('broken'): print('  SCRIPT', l.rstrip()[:420])
pool = concurrent.futures.ThreadPoolExecutor(a.shares)
for name in a.sets.split(','):
    step, begun = (a.seeds + a.shares - 1) // a.shares, time.time(); parts = [(i, i * step, min(a.seeds, (i + 1) * step)) for i in range(a.shares) if i * step < a.seeds]
    env = lambda b, e: dict(STEP='play', SET=name, KIND=name.split('-')[0], SEEDS=f'{b}-{e}', **({'LATE': '1'} if name.endswith('-late') else {}))
    done = list(pool.map(lambda x: play(f'{name}.{x[0]:02d}', **env(*x[1:])), parts)); sums, skipped = collections.Counter(), collections.Counter()
    for (i, b, e), (code, lines) in zip(parts, done):
        share = next((l.split('\t') for l in lines if l.startswith('share\t')), None)
        print(f'SHARE {name} {i:02d} seeds {b}-{e} exit {code}, last line {lines[-1][:160]!r}', 'played %s, with a complaint %s, skipped %s, in %s' % tuple(share[3:7]) if share else 'NO COUNT')
        if share: sums.update(played=int(share[3]), broken=int(share[4]), skipped=int(share[5]))
        if code or not share or lines[-1] != 'PASS': bad.append(f'{name} {i:02d}'); print('\n'.join('    ' + l[:300] for l in lines[-30:]))
        for l in lines:
            if l.startswith('skipped\t'): skipped[l.split('\t')[2]] += int(l.split('\t')[1])
    print(f"SET {name}: {a.seeds} seeds, {sums['played']} played, {sums['broken']} with a complaint, {sums['skipped']} skipped, {a.seeds - sums['played'] - sums['skipped']} without an account, in {time.time() - begun:.0f} s")
    for why, n in skipped.most_common(): print(f'  SKIPPED {n}: {why}')
    if sum(skipped.values()) != sums['skipped'] or sums['played'] + sums['skipped'] != a.seeds: bad.append(f'{name}: seeds without an account')
    sys.stdout.flush()
    if subprocess.run([sys.executable, os.path.join(here, 'firstlist.py'), os.path.join(out, name)], env={**os.environ, 'SHARES': str(a.shares)}).returncode: bad.append(f'{name}: mail from before the first list')
    for tests in a.tests:
        if subprocess.run([sys.executable, os.path.join(here, 'thirtyone.py'), tests, os.path.join(out, name)], env={**os.environ, 'SHARES': str(a.shares)}).returncode: bad.append(f'{name}: the known orders of {tests}')
if a.kinds:
    begun = time.time(); play('joined', STEP='join', IN=os.path.join(out, '*.[0-9][0-9].finds'))
    done = list(pool.map(lambda i: play(f'short.{i:02d}', STEP='shorten', IN=os.path.join(out, 'joined.finds'), SHARE=str(i), SHARES=str(a.shares)), range(a.shares)))
    for i, (code, lines) in enumerate(done):
        if code: bad.append(f'shortening {i:02d}'); print('\n'.join('    ' + l[:300] for l in lines[-20:]))
    code, lines = play('kinds', STEP='print', IN=os.path.join(out, 'short.[0-9][0-9].finds')); print(f'KINDS, shortened in {time.time() - begun:.0f} s'); print('\n'.join(lines))
    if code: bad.append('kinds')
print('RUNS_DONE', 'complete' if not bad else 'INCOMPLETE: ' + '; '.join(bad)); sys.exit(bool(bad))
