# usage: told.py <runner log or jsonl> [<set> ...]   among the plays of the base: topics that are missing though their last word was a subscribe, by what its answer said
import sys, re, json, gzip, base64, collections
raw = open(sys.argv[1]).read()
if 'RESULTS-BEGIN' in raw:
    sets = {m[1]: [json.loads(l) for l in gzip.decompress(base64.b64decode(re.sub(r'\s', '', m[2]))).decode().splitlines()] for m in re.finditer(r'RESULTS-BEGIN (\S+)\n(.*?)RESULTS-END', raw, re.S)}
else: sets = {'local': [json.loads(l) for l in raw.splitlines()]}
one = lambda t: {'T': 'X', 'T.>': 'X.>'}.get(t, t)
FOLLOW = {'X': ['X'], 'T': ['X'], 'W': ['X', 'X.>'], 'X+team': ['X', 'team']}
END = {'X': ['X'], 'T': ['X'], 'W': ['X', 'X.>'], 'all': ['X', 'X.>', 'team']}
def last_word(p):
    """For each topic the place of its last request in the order of the asks, or None where that is no subscribe. -1 is the subscribe before the order. A request from before the first call ends only what was not asked for since."""
    word, named = ({'X': -1, 'X.>': -1}, {'X.>'}) if p['begin'] == 'W' else ({}, set())
    for at, r in enumerate(p['order']):
        if 'changed nothing' in json.dumps(p['answers'][at]): continue
        verb, which = r.split(':')
        if verb in ('f', 'fs'):
            for t in FOLLOW[which]: word[t] = at
            named.add('X.>' if which == 'W' else 'X')
            continue
        for t in END[which]:
            if t not in word or (which == 'W' and t == 'X' and 'X' in named): continue
            if verb == 'old' and word[t] != -1: continue
            word[t] = None
            named.discard(t)
    return {t: at for t, at in word.items() if at is not None}
def told(p, t, at):
    if at == -1: return 'answered as followed (before the order)'
    a = p['answers'][at]
    if a == 'open': return 'no answer'
    if isinstance(a, str): return 'an error: ' + re.sub(r'\s+', ' ', a)[:110]
    if a.get('error'): return 'the subscribe failed: ' + a['error'][:70]
    names = {one(n) for k in ('added', 'already') for n in a.get(k) or []}
    return 'answered as followed' if t in names else 'the answer does not name it'
for name, plays in sets.items():
    if len(sys.argv) > 2 and name not in sys.argv[2:]: continue
    ok = [p for p in plays if 'failed' not in p]
    print(f'== {name}: {len(plays)} plays, {len(plays) - len(ok)} not played')
    for where in ('followed', 'saved', 'row'):
        c = collections.Counter(); hit = collections.defaultdict(list)
        for p in ok:
            have = {one(t) for t in p[where]}
            for t, at in last_word(p).items():
                if t in have: continue
                k = (told(p, t, at), p['end']); c[k] += 1; hit[k].append((p, t))
        orders = {json.dumps([p['order'], p['end'], p['begin']]) for v in hit.values() for p, _ in v}
        print(f'  missing in "{where}": {len(orders)} orders')
        for (what, end), n in sorted(c.items()):
            print(f'     {n:5}  {end:6} {what}')
            if what.startswith(('answered as followed', 'the answer does not')):
                for p, t in hit[(what, end)][:6]: print('             ', t, p['begin'], p['order'], json.dumps(p['answers'])[:330], 'followed', p['followed'], 'saved', p['saved'], 'row', p['row'])
