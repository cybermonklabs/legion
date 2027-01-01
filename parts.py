"""parts.py <rows> <out.jsonl> <port> <numbers>: where a search by meaning spends its time and its blocks, for each kind of text, read from the plan of the statement that the program sends.
Parts: 1 copies (search_texts_copied), 2 exact (the distances again from embeddings), 3 look (each text as it stood at the past time), 4 full (search_texts_nearest), 5 issues (the issues behind the texts), and what is left of the statement.
Alone: each search asked once, then its statement explained two times on one connection; the second counts, all it needs is in memory then as far as it fits.
Under load: four others ask the recorded searches at the same time, in a mixed order, and each statement is explained once on a new connection; the first counts.
It keeps no text of a plan but the names of tables, indexes and steps."""
import collections, json, os, random, re, statistics as S, sys, threading, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__))); import rt
rows = {str(x['n']): x for x in json.load(open(sys.argv[1]))}; out, port, want = sys.argv[2], int(sys.argv[3]), sys.argv[4].split(',')
CALL = re.compile(r"search_texts_(copied|nearest)\('(\w+)'"); PARTS = ('copies', 'exact', 'look', 'full', 'issues'); ISSUES = {'CTE meaning_ask_issues': 'ask_part', 'CTE meaning_message_issues': 'message_block'}
num = lambda p: [p['Actual Total Time'] * p['Actual Loops'], p.get('Shared Hit Blocks', 0), p.get('Shared Read Blocks', 0)]
def walk(p, above=()):
    yield p, above
    for x in p.get('Plans', []): yield from walk(x, (p, *above))
def tops(p):
    """The topmost sub-selects that a node asks for each of its rows."""
    for x in p.get('Plans', []):
        if x.get('Parent Relationship') == 'SubPlan': yield x
        elif x.get('Parent Relationship') != 'InitPlan': yield from tops(x)
def kinds_of(p): return {m.group(2) for x, _ in walk(p) for m in [CALL.search(x.get('Function Call', ''))] if m}
def read(one):
    found = collections.defaultdict(lambda: {k: [0.0, 0, 0] for k in PARTS} | dict(looked=0, kept=0, copies_rows=0, exact_rows=0, full_runs=0))
    def add(kind, part, p): found[kind][part] = [a + b for a, b in zip(found[kind][part], num(p))]
    for p, above in walk(one['Plan']):
        m = CALL.search(p.get('Function Call', ''))
        if m:
            add(m.group(2), 'copies' if m.group(1) == 'copied' else 'full', p); n = round(p['Actual Rows'] * p['Actual Loops'])
            if m.group(1) == 'copied': found[m.group(2)]['copies_rows'] += n
            else: found[m.group(2)]['full_runs'] += p['Actual Loops']
        if p.get('Subplan Name') in ISSUES: add(ISSUES[p['Subplan Name']], 'issues', p)
        if p['Node Type'] == 'Subquery Scan' and p.get('Alias') == 'tested':
            kinds = next((k for k in map(kinds_of, (p, *above)) if k), set())
            if len(kinds) != 1: raise ValueError(f'a look at {len(kinds)} kinds')
            kind = kinds.pop(); k = found[kind]; k['kept'] += round(p['Actual Rows'] * p['Actual Loops']); k['looked'] += round((p['Actual Rows'] + p.get('Rows Removed by Filter', 0)) * p['Actual Loops'])
            for x in tops(p):
                exact = any(y.get('Relation Name') == 'embeddings' for y, _ in walk(x)); add(kind, 'exact' if exact else 'look', x)
                if exact: k['exact_rows'] += x['Actual Loops']
    if not found: raise ValueError('no comparison of copies')
    whole = [one['Execution Time'], one['Plan'].get('Shared Hit Blocks', 0), one['Plan'].get('Shared Read Blocks', 0)]; rest = [w - sum(k[x][i] for k in found.values() for x in PARTS) for i, w in enumerate(whole)]
    return dict(planning=one.get('Planning Time', 0), whole=whole, rest=rest, kinds=found)
def bare(p): return [p['Node Type'], '/'.join(str(p[k]) for k in ('Subplan Name', 'CTE Name', 'Function Name', 'Relation Name', 'Alias', 'Index Name', 'Parallel Aware') if p.get(k)), round(p['Actual Total Time'], 3), p['Actual Rows'], p['Actual Loops'], p.get('Rows Removed by Filter', 0), p.get('Shared Hit Blocks', 0), p.get('Shared Read Blocks', 0), [bare(x) for x in p.get('Plans', [])]]
said, keep = [], open(out, 'w')
def page(n, how, which):
    state, text, _ = rt.get(port, f'/_page?name={n}', wait=120)
    try: plans = json.loads(text) if state == 200 else None; one = plans[which][0]; x = dict(n=n, how=how, **read(one)); x['first'] = plans[0][0]['Execution Time']
    except Exception as e: code = re.search(r'SQLSTATE \w{5}', str(text)); print(f'PARTS {n} {how}: FAILED {type(e).__name__} {e if isinstance(e, ValueError) and plans else ""} {state} {code.group(0) if code else ""}', flush=True); said.append(n); return None
    keep.write(json.dumps(dict(x, plan=bare(one['Plan']))) + '\n'); keep.flush(); return x
got = {'alone': {}, 'under load': {}}
for n in want:
    a = rt.search(port, rows[n], 0, wait=60); held = rt.get(port, f'/_hold?name={n}')[1].strip()
    if a['status'] != 200: print(f"PARTS {n}: the search itself ends with {a['status']}")
    if held != 'true': print(f"PARTS {n}: FAILED, no statement is held; the search ends with {a['status']}, degraded {a['degraded']}"); said.append(n); continue
    x = page(n, 'alone', 1)
    if x: got['alone'][n] = x
halt, asked = threading.Event(), []
def other(k):
    order = [x for x in rows.values() if int(x['n']) <= 1000]; random.Random(7377 + k).shuffle(order); i = 0
    while not halt.is_set(): b = rt.search(port, order[i % len(order)], wait=60); asked.append((b['ms'], b['status'])); i += 1
T = [threading.Thread(target=other, args=(k,)) for k in range(4)]; [t.start() for t in T]; time.sleep(5)
for n in want:
    if n in got['alone']:
        x = page(n, 'under load', 0)
        if x: got['under load'][n] = x
halt.set(); [t.join() for t in T]
NAME = {'copies': '1 the comparison of the copies', 'exact': '2 the exact distances again', 'look': '3 the look at the past time', 'full': '4 the full read', 'issues': '5 the issues behind the texts'}
def told(title, X):
    mid = lambda v: S.median(v) if v else 0; top = lambda v: max(v) if v else 0; tell = lambda what, v: print(f"   {what:52} ms middle {mid([a[0] for a in v]):6.0f} largest {top([a[0] for a in v]):6.0f} | blocks touched, middle {mid([a[1] + a[2] for a in v]):8.0f} | from disk, middle {mid([a[2] for a in v]):7.0f} largest {top([a[2] for a in v]):7.0f}")
    print(f"PARTS {title}: {len(X)} searches | planning, ms: middle {mid([x['planning'] for x in X]):.0f}"); tell('the whole statement', [x['whole'] for x in X])
    for kind in sorted({k for x in X for k in x['kinds']}):
        K = [x['kinds'][kind] for x in X if kind in x['kinds']]; print(f"  {kind}, in {len(K)} searches | texts compared again, middle {mid([k['exact_rows'] for k in K]):.0f} largest {top([k['exact_rows'] for k in K])} | texts looked at, middle {mid([k['looked'] for k in K]):.0f} largest {top([k['looked'] for k in K])} | of these kept, middle {mid([k['kept'] for k in K]):.0f} | full read in {sum(k['full_runs'] > 0 for k in K)}")
        for p in PARTS:
            if any(k[p][0] or k[p][1] for k in K): tell(NAME[p], [k[p] for k in K])
    tell('what is left of the statement', [x['rest'] for x in X]); sys.stdout.flush()
for how in got:
    X = got[how]; nearby = [x for n, x in X.items() if int(n) < 1000]
    if nearby: told(f'{how.upper()}, the searches together', nearby)
    for n in X:
        if int(n) >= 1000: told(f'{how.upper()}, search {n}', [X[n]])
ms = sorted(a for a, _ in asked); print(f"THE LOAD BESIDE: {len(asked)} searches, middle {S.median(ms) if ms else 0:.0f} ms, p95 {ms[max(0, -(-len(ms) * 95 // 100) - 1)] if ms else 0}, not answered {sum(s != 200 for _, s in asked)}"); print('PARTS', len(got['alone']), 'alone,', len(got['under load']), 'under load, failed', said); sys.exit(2 if said else 0)
