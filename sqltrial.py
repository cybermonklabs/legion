"""sqltrial.py <port> <list-targets.json> <out.jsonl> <file.trial.py>: one other form of the lists' SQL against the statement that the server sent, with the server's own arguments, by turns, on the database as it stands."""
import json, os, re, sys, urllib.request as r
port, targets, out, path = sys.argv[1], json.load(open(sys.argv[2])), open(sys.argv[3], 'a'), sys.argv[4]; name = os.path.basename(path)[:-len('.trial.py')]
def get(p, body=None):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{p}', data=None if body is None else json.dumps(body).encode(), headers={'Z-As': 'alice'}), timeout=120) as a: return a.status, a.read().decode(), a.headers
    except r.HTTPError as e: return e.code, e.read().decode(), {}
def say(*a): print('TRIAL', name, '|', *a, flush=True)
form = {}; exec(compile(open(path).read(), path, 'exec'), form); settings = form.get('SETTINGS', []); mid = lambda v: sorted(v)[len(v) // 2]; import time
def one(t, times, plan=False):
    get('/_statement'); get(t['target']); get('/_statement'); began = time.time(); status, body, _ = get(t['target']); read = (time.time() - began) * 1000; held = json.loads(get('/_statement')[1]); sql = held['sql']
    cut = re.search(r"'(20\d\d-\d\d-\d\d[^']*)'::timestamptz", sql); new = form['change'](sql, cut[0] if cut else None)
    if status != 200 or new == sql: return None if status == 200 else f'the read gives {status}'
    a1 = get('/_run', dict(sql=sql, times=times)); b1 = get('/_run', dict(sql=new, settings=settings, times=times, plan=plan)); a2 = get('/_run', dict(sql=sql, times=times)); b2 = get('/_run', dict(sql=new, settings=settings, times=times))
    for s, text, _ in (a1, b1, a2, b2):
        if s != 200: return f'{s} {text[:300]}'
    a, b, a_, b_ = (json.loads(x[1]) for x in (a1, b1, a2, b2)); was, now = a['ms'] + a_['ms'], b['ms'] + b_['ms']
    got = dict(trial=name, shape=t['shape'], at=t['at'], read=round(read), was=was, now=now, same=a['sha'] == b['sha'] == a_['sha'] == b_['sha'] and a['rows'] == b['rows'], rows=a['rows'], whole=round(max(read - held['ms'], 0) + max(now)), before=round(max(read - held['ms'], 0) + max(was)))
    out.write(json.dumps(dict(got, plan=b['plan'], sql=new if plan else None)) + '\n'); out.flush(); return got
def line(g): return f"{g['shape']} | {g['at']} | statement {mid(g['was']):.0f}, trial {mid(g['now']):.0f} ms ({min(g['now']):.0f} to {max(g['now']):.0f}) | rows {'the same' if g['same'] else 'NOT THE SAME'}, {g['rows']}"
began, quick = time.time(), ('page of 50, every project', 'page of 250', 'in progress', 'page of 50, no priority, every project'); ok, better = True, 0
quick, BAR = form.get('QUICK', quick), float(os.environ.get('BAR', 290))
for t in targets:
    if t['shape'] in quick and t['at'] in ('a day', '4% changed'):
        g = one(t, 2, plan=t['shape'] == quick[0])
        if isinstance(g, str): say('REFUSED', t['shape'], t['at'], g); ok = False; break
        if g is None: say(t['shape'], '|', t['at'], '| the text is unchanged'); continue
        say('QUICK', line(g)); ok &= g['same']; better += t['at'] == 'a day' and mid(g['now']) < 0.95 * mid(g['was'])
if not ok or not better and not form.get('WHOLE'): say(f"STOPS after the quick look: {'an error or another answer' if not ok else 'no list is 5% faster a day back'}; {time.time() - began:.0f} s"); sys.exit(0)
held, left = {}, []
for t in targets:
    g = one(t, 2)
    if isinstance(g, str): say('REFUSED', t['shape'], t['at'], g); ok = False; continue
    if g is None: left.append(t['shape']); g = dict(shape=t['shape'], at=t['at'], whole=t['was'], before=t['was'], same=True, was=[t['was']], now=[t['was']], rows=0)
    else: say(line(g))
    held[(t['shape'], t['at'])] = g; ok &= g['same']
clock = [k for k in held if '%' not in k[1]]; slow, was = {}, {}
for s, at in clock: slow[s] = max(slow.get(s, 0), held[(s, at)]['whole']); was[s] = max(was.get(s, 0), held[(s, at)]['before'])
half = lambda v: (sorted(v)[(len(v) - 1) // 2] + sorted(v)[len(v) // 2]) / 2
worse = [(k[0], k[1], round(mid(g['was'])), round(mid(g['now']))) for k, g in held.items() if '%' in k[1] and mid(g['now']) > max(g['was']) + 1 and min(g['now']) > mid(g['was'])]
from steady import said, steady
def slower(shape, at):
    """The statement that looked slower, ten times more beside the base and the base beside itself."""
    t = next(t for t in targets if (t['shape'], t['at']) == (shape, at)); get('/_statement'); get(t['target']); sql = json.loads(get('/_statement')[1])['sql']; cut = re.search(r"'(20\d\d-\d\d-\d\d[^']*)'::timestamptz", sql); new = form['change'](sql, cut[0] if cut else None)
    ms = lambda text, own: (lambda a: json.loads(a[1])['ms'][-1])(get('/_run', dict(sql=text, settings=own, times=1))); s = steady(lambda: ms(sql, []), lambda: ms(new, settings)); say(f"AGAIN {shape} | {at} | {said(s)}"); out.write(json.dumps(dict(trial=name, shape=shape, at=at, steady=s)) + '\n'); return s['slower']
looked, worse = len(worse), [w for w in worse if slower(w[0], w[1])]
say(f"RESULT: median of {len(slow)} kept lists {half(list(slow.values())):.0f} ms, by the parent's statement {half(list(was.values())):.0f}, bar {BAR:.0f} | slowest page {max(slow.values())} ms ({max(slow, key=slow.get)}), limit 1,000 | rows {'the same everywhere' if ok else 'NOT THE SAME or refused somewhere'} | at 0, 2.94 or 4% {looked} looked slower at three reads, {len(worse)} are at ten: {worse[:8]} | text unchanged in {len(set(left))} lists | {time.time() - began:.0f} s")
say('RESULT' , 'MEETS THE BAR' if ok and half(list(slow.values())) <= BAR and max(slow.values()) < 1000 and not worse else 'does not meet it')
