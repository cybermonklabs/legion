# run.py --shares N [--seeds N] [--sets A,B] [--tests 883|d8] [--kinds] [--minutes N] [--binary FILE] [--build] [--out DIR]
# builds the runs of this tree and plays them in N shares, as many as the job has processors: a container sees those of its
# whole host. A set is drawn, more or beside, with -late for a host whose call returns after its word. Each seed is
# accounted for: played, or skipped with its reason. A run that goes round is cut and is a complaint, and its share goes on behind it. The last line is RUNS_DONE complete, or what is missing. --build stops
# after the build, whose file is play.test in DIR.
import argparse, builtins, collections, concurrent.futures, functools, glob, json, os, re, subprocess, sys, tempfile, time
print = functools.partial(builtins.print, flush=True)
here = os.path.dirname(os.path.abspath(__file__)); root = os.path.abspath(os.path.join(here, '../..'))
p = argparse.ArgumentParser(); p.add_argument('--seeds', type=int, default=40000); p.add_argument('--shares', type=int, required=True)
p.add_argument('--sets', default='beside'); p.add_argument('--tests', action='append', default=[]); p.add_argument('--kinds', action='store_true'); p.add_argument('--minutes', type=int, default=60)
p.add_argument('--binary'); p.add_argument('--build', action='store_true'); p.add_argument('--out'); a = p.parse_args()
out = a.out or tempfile.mkdtemp(prefix='runs-'); os.makedirs(out, exist_ok=True); binary, bad = a.binary and os.path.abspath(a.binary), []
if not binary:
    if not os.path.isdir(os.path.join(root, 'nativeclient')): sys.exit(f'RUNS_DONE nothing is built: there is no nativeclient in {root}')
    binary = os.path.join(out, 'play.test'); r = subprocess.run(['go', 'test', '-c', '-vet=off', '-o', binary, './nativeclient'], cwd=root); print('BUILD', r.returncode)
    if r.returncode: sys.exit('RUNS_DONE nothing is built')
    if a.build: sys.exit()
def play(name, **env):
    log = os.path.join(out, name + '.log')
    with open(log, 'w') as to:
        r = subprocess.run([binary, '-test.run', env.pop('test', '^TestCluster$'), '-test.timeout', f'{a.minutes}m'], stdout=to, stderr=subprocess.STDOUT,
            env={**os.environ, 'GOMAXPROCS': '1', 'GOGC': '400', 'RUNS': os.path.join(here, 'runs.json'), 'FORM': os.environ.get('FORM') or open(os.path.join(here, 'form.txt')).read().strip(), 'OUT': os.path.join(out, name), **env})
    return r.returncode, open(log, errors='replace').read().rstrip('\n').split('\n')
def share(name, kind, b, e, **env):
    # The parts of a share: a new one begins behind each run that nothing but the end of the process could stop.
    parts = []
    while b < e:
        code, lines = play(name + (f'-{len(parts)}' if parts else ''), STEP='play', SET=name.split('.')[0], KIND=kind, SEEDS=f'{b}-{e}', **env)
        parts.append((b, e, code, lines)); behind = re.match(r'goes on behind\t(\d+)', lines[-1])
        if code != 3 or not behind: break
        b = int(behind[1]) + 1
    return parts
def told(name, parts, sums, skipped, most):
    for b, e, code, lines in parts:
        has = next((l.split('\t') for l in lines if l.startswith('share\t')), None)
        print(f'SHARE {name} seeds {b}-{e} exit {code}, last line {lines[-1][:160]!r}', 'played %s, with a complaint %s, skipped %s, in %s' % tuple(has[3:7]) if has else 'NO COUNT')
        if has: sums.update(played=int(has[3]), broken=int(has[4]), skipped=int(has[5]))
        if not has or (code, lines[-1]) != (0, 'PASS') and not (code == 3 and lines[-1].startswith('goes on behind')): bad.append(name); print('\n'.join('    ' + l[:300] for l in lines[-30:]))
        for l in lines:
            if l.startswith('skipped\t'): skipped[l.split('\t')[2]] += int(l.split('\t')[1])
            if l.startswith('most\t'): k, x, y = l.split('\t')[1:]; was = most.get(k, (0, 0)); most[k] = max(was[0], int(x)), max(was[1], int(y))
count = len(json.load(open(os.path.join(here, 'runs.json')))['scripts']); sums = collections.Counter()
told('scripts', share('scripts', 'scripts', 0, count), sums, collections.Counter(), {}); print(f"SCRIPTS {count}: {sums['played']} played, {sums['broken']} broken")
if sums['played'] != count: bad.append('scripts')
for l in (l for f in sorted(glob.glob(os.path.join(out, 'scripts*.tsv'))) for l in open(f)):
    if l.split('\t')[1].startswith('broken'): print('  SCRIPT', l.rstrip()[:420])
pool = concurrent.futures.ThreadPoolExecutor(a.shares)
for name in a.sets.split(','):
    step, begun = (a.seeds + a.shares - 1) // a.shares, time.time(); parts = [(i, i * step, min(a.seeds, (i + 1) * step)) for i in range(a.shares) if i * step < a.seeds]
    late = {'LATE': '1'} if name.endswith('-late') else {}; sums, skipped, most = collections.Counter(), collections.Counter(), {}
    for (i, _, _), done in zip(parts, pool.map(lambda x: share(f'{name}.{x[0]:02d}', name.split('-')[0], *x[1:], **late), parts)): told(f'{name}.{i:02d}', done, sums, skipped, most)
    print(f"SET {name}: {a.seeds} seeds, {sums['played']} played, {sums['broken']} with a complaint, {sums['skipped']} skipped, {a.seeds - sums['played'] - sums['skipped']} without an account, in {time.time() - begun:.0f} s")
    for why, n in skipped.most_common(): print(f'  SKIPPED {n}: {why}')
    if sum(skipped.values()) != sums['skipped'] or sums['played'] + sums['skipped'] != a.seeds: bad.append(f'{name}: seeds without an account')
    print('  MOST in one moment and in one minute of a run:', '; '.join(f'{k} {x} {y}' for k, (x, y) in sorted(most.items())))
    rounds = [l for f in glob.glob(os.path.join(out, name + '.*.tsv')) for l in open(f) if 'goes round' in l]; print(f'  GO ROUND: {len(rounds)} runs')
    for l in rounds[:12]: print('    ' + l.split('\t')[0][:120], re.search(r'goes round[^"]*', l)[0][:300])
    if subprocess.run([sys.executable, os.path.join(here, 'everyseed.py'), 'pack', os.path.join(out, name)]).returncode: bad.append(f'{name}: the line of every seed')
    if subprocess.run([sys.executable, os.path.join(here, 'firstlist.py'), os.path.join(out, name)], env={**os.environ, 'SHARES': str(a.shares)}).returncode: bad.append(f'{name}: mail from before the first list')
    for tests in a.tests:
        if subprocess.run([sys.executable, os.path.join(here, 'thirtyone.py'), tests, os.path.join(out, name)], env={**os.environ, 'SHARES': str(a.shares)}).returncode: bad.append(f'{name}: the known orders of {tests}')
if a.kinds:
    begun = time.time(); play('joined', STEP='join', IN=os.path.join(out, '*.[0-9][0-9]*.finds'))
    done = list(pool.map(lambda i: play(f'short.{i:02d}', STEP='shorten', IN=os.path.join(out, 'joined.finds'), SHARE=str(i), SHARES=str(a.shares)), range(a.shares)))
    for i, (code, lines) in enumerate(done):
        if code not in (0, 3): bad.append(f'shortening {i:02d}'); print('\n'.join('    ' + l[:300] for l in lines[-20:]))
        elif code: print(f'SHORTENING {i:02d} ends early: ' + next((l for l in lines if l.startswith('goes round')), '')[:600])
    code, lines = play('kinds', STEP='print', IN=os.path.join(out, 'short.[0-9][0-9].finds')); print(f'KINDS, shortened in {time.time() - begun:.0f} s'); print('\n'.join(lines))
    if code: bad.append('kinds')
print('RUNS_DONE', 'complete' if not bad else 'INCOMPLETE: ' + '; '.join(bad)); sys.exit(bool(bad))
