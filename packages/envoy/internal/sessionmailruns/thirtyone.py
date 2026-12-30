# thirtyone.py TESTS PREFIX RUNS...: the known orders among the runs whose logs are PREFIX.*.gz. TESTS is "883", for the fourteen, or
# "d8", for the seventeen. Each is found by its wrong act in the log. "Named" says that the judge complains of it at that
# moment. Even seeds are the tester's way of putting steps beside moments, odd ones have them in a row. For each order the
# shortest runs are printed whole, as RUN lines, so that another core can play them. A run that a test cannot judge is
# named with the reason, and the end is a failure then.
import collections, glob, gzip, importlib.util, json, multiprocessing, os, re, sys, traceback
here = os.path.dirname(os.path.abspath(__file__))
sys.dont_write_bytecode = True
def load(f):
    argv, sys.argv = sys.argv, [f]
    s = importlib.util.spec_from_file_location(f[:-3], os.path.join(here, f)); m = importlib.util.module_from_spec(s); s.loader.exec_module(m); sys.argv = argv; return m
LINES = {'883': ['1', '2', '3', '4', '5', '6a', '6b', '6c', '7a', '7b', '8', '9', '10', '11', 'neighbour'],
         'd8': ['1', '2', '3', '3, the other half', '4', '5', '6', '7', '8', '9', '10', '11', '12', '13', '14', '15', 'the judge wants the word move', 'N0']}
def one(job):
    tests, f = job; test = load('exact14.py' if tests == '883' else 'exact.py').test; hits, runs, cur, lines, unjudged = collections.defaultdict(list), 0, None, [], []
    def done():
        # One run that cannot be judged says so, and the others count.
        try: r, named, *rest = test(lines)
        except Exception as e:
            at = traceback.extract_tb(e.__traceback__)[-1]; unjudged.append((cur, f'{type(e).__name__} in {os.path.basename(at.filename)}, line {at.lineno}: {e}')); return
        restored = rest[0]
        for o in r: hits[o].append((len(lines), cur, o in named, restored))
    for l in gzip.open(f, 'rt'):
        if l.startswith('=== RUN'):
            if cur: done()
            cur, lines = l.split()[2][2:], []; runs += 1
        else: lines.append(l)
    if cur: done()
    return runs, dict(hits), unjudged
if __name__ == '__main__':
    tests, prefix = sys.argv[1:3]; hits, runs, unjudged = collections.defaultdict(list), 0, []
    with multiprocessing.Pool(int(os.environ.get('SHARES') or os.cpu_count())) as pool:
        for n, h, no in pool.imap_unordered(one, [(tests, f) for f in sorted(glob.glob(prefix + '.*.gz')) if not f.endswith('.runs.gz')]):
            runs += n; unjudged += no
            for o, v in h.items(): hits[o] += v
    seed = lambda name: int(re.search(r'_(\d+)/', name)[1]); odd = lambda h: sum(1 for x in h if seed(x[1]) % 2)
    print(f'#### the known orders of {tests} among {runs} runs of {os.path.basename(prefix)}, {len(unjudged)} of them not judged')
    print('| Order | Named | even seeds | odd seeds | no restore | Reached, judge silent | Seeds named | Seeds silent |\n| --- | --- | --- | --- | --- | --- | --- | --- |')
    wanted = {}
    for o in LINES[tests] + ['panic']:
        h = sorted(hits.get(o, [])); y, no = [x for x in h if x[2]], [x for x in h if not x[2]]
        print(f"| {o} | {len(y)} | {len(y) - odd(y)} | {odd(y)} | {sum(1 for x in y if not x[3])} | {len(no)} | {' '.join(str(seed(x[1])) for x in y[:4])} | {' '.join(str(seed(x[1])) for x in no[:4])} |")
        for x in y[:40] + no[:6]: wanted.setdefault(x[1], []).append(o + (' named' if x[2] else ' silent'))
    for name, _ in unjudged[:20]: wanted.setdefault(name, []).append('not judged')
    for f in sorted(glob.glob(prefix + '.*.runs.gz')):
        for l in gzip.open(f, 'rt'):
            name, run = l.rstrip('\n').split('\t')
            for o in wanted.pop(name, []): print('RUN', o, name, run, sep='\t')
    for name in wanted: print('RUN LACKS', name)
    for why, n in collections.Counter(why for _, why in unjudged).most_common(): print(f'NOT JUDGED {n}: {why}; seeds', ' '.join(str(seed(x)) for x, w in unjudged if w == why)[:200])
    sys.exit(bool(unjudged))
