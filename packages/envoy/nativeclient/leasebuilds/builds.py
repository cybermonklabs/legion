# builds.py WORKERS [ID...]: each broken build of builds.json, WORKERS side by side. A build is an edit of the part with
# one rule taken out. First its own tests have to find it, then the search with the judge: 1,000 random orders in two
# ways, 6,000, and every order of two events. One line per build, and a count at the end.
import concurrent.futures as cf, json, os, re, shutil, subprocess, sys, tempfile
# Each build is compiled inside the folder, since the module is that of packages/envoy around it.
here = os.path.dirname(os.path.abspath(__file__)); inside = here + '/out'; os.makedirs(inside, exist_ok=True); workers, only = int(sys.argv[1]), sys.argv[2:]
env = dict(os.environ, GOWORK='off', GOFLAGS='-mod=mod -p=1', GOMAXPROCS='2')
steps = (('1,000 random', 'RandomOrders', {'PLAYS': '1000'}), ('6,000 random', 'RandomOrders', {'PLAYS': '6000'}), ('two events', 'EveryOrder', {'DEPTH': '2'}))

def finds(text):
    f = {}
    for m in re.finditer(r'lease_search_test\.go:\d+: ([^\n]*?), in (\d+) of (\d+) orders', text): f[m[1]] = f.get(m[1], 0) + int(m[2])
    return f

def run(binary, args, more, limit):
    try:
        p = subprocess.run([binary, '-test.v', f'-test.timeout={limit}s', *args], env=dict(env, **more), capture_output=True, text=True, errors='replace', timeout=limit + 30)
        return p.returncode, p.stdout
    except subprocess.TimeoutExpired:
        return 124, ''

def compiled(d, edit=None):
    shutil.copytree(here, d, dirs_exist_ok=True, ignore=shutil.ignore_patterns('out', 'before', '*.log'))
    if edit:
        path = f"{d}/nativeclient/{edit['file']}"; text = open(path).read()
        if text.count(edit['old']) != 1: return f"has {text.count(edit['old'])} places"
        open(path, 'w').write(text.replace(edit['old'], edit['new']))
    p = subprocess.run(['go', 'test', '-c', '-vet=off', '-o', f'{d}/s.test', './nativeclient'], env=env, cwd=d, capture_output=True, text=True)
    return 'does not compile: ' + ' '.join(p.stderr.split())[:200] if p.returncode else ''

def failing(d):
    code, text = run(d + '/s.test', ['-test.run', '^TestLease', '-test.skip', 'RandomOrders|EveryOrder|UnderTheWatch'], {}, 60)
    return re.findall(r'^\s*--- FAIL: (\S+)', text, re.M) or (['panic or no end'] if code else [])

def judged(edit, base):
    with tempfile.TemporaryDirectory(dir=inside) as d:
        if wrong := compiled(d, edit): return edit, wrong, [], '', ''
        own = [n for n in failing(d) if n not in red]
        for name, test, more in steps:
            code, text = run(d + '/s.test', ['-test.run', '^TestLease' + test], more, 300)
            new = [w for w, n in finds(text).items() if n > 3 * base[name].get(w, 0) + (5 if w in base[name] else 0)]
            if code and not finds(text): new = ['panic or no end']
            if new: return edit, '', own, name, new[0]
        return edit, '', own, '', ''

base = {}
with tempfile.TemporaryDirectory(dir=inside) as d:
    if wrong := compiled(d): sys.exit('the part itself ' + wrong)
    red = set(failing(d))
    for name, test, more in steps: base[name] = finds(run(d + '/s.test', ['-test.run', '^TestLease' + test], more, 300)[1])
print('the part itself: failing tests', sorted(red), 'stops', base, flush=True)
todo = [b for b in json.load(open(here + '/builds.json')) if not only or b['id'] in only]
count, by_kind = {}, {}
with cf.ThreadPoolExecutor(workers) as pool:
    for edit, wrong, own, by, what in pool.map(lambda b: judged(b, base), todo):
        named = any(n.startswith(edit['case']) or n.split('/')[-1].startswith(edit['case']) for n in own)
        kind = 'NOT PLAYED' if wrong else ('tests ' if own else 'NO TEST ') + ('and search' if by else 'and NO SEARCH')
        count[kind] = count.get(kind, 0) + 1; by_kind.setdefault(kind, []).append(edit['id'])
        print(f"{kind}: {edit['id']} [{edit['case']}{'' if named or wrong else ', but it fails ' + own[0] if own else ''}] {wrong}{by + ': ' + what if by else ''}", flush=True)
print('builds:', len(todo), count)
for kind, ids in by_kind.items():
    if kind != 'tests and search': print(f"{kind}, {len(ids)}: {' '.join(ids)}")
missed = [i for kind, ids in by_kind.items() if kind.startswith(('NOT PLAYED', 'NO TEST')) for i in ids]
if missed or not todo: sys.exit(f"{len(missed)} builds were not played or seen by no test")
