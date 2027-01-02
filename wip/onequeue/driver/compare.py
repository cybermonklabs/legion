# usage: compare.py <runner log> [<host-length> ...]   reads the packed results and compares head with base
import sys, re, json, gzip, base64, collections
text = open(sys.argv[1]).read()
sets = {m[1]: [json.loads(l) for l in gzip.decompress(base64.b64decode(re.sub(r'\s', '', m[2]))).decode().splitlines()] for m in re.finditer(r'RESULTS-BEGIN (\S+)\n(.*?)RESULTS-END', text, re.S)}
TOPICS = {'X': ['X'], 'W': ['X', 'X.>'], 'T': ['X'], 'X+team': ['X', 'team']}
one = lambda t: 'X' if t == 'T' else ('X.>' if t == 'T.>' else t)
UNCHANGED = 'changed nothing'
def rule(p):
    """What the session follows if each request counts in the order of the calls. A person's request of before the first call ends only what was not asked for since."""
    order, begin, answers = p['order'], p['begin'], p['answers']
    now, named = set(), set()
    if begin == 'W': now |= {'X', 'X.>'}; named |= {'X.>'}
    asked = {t: -1 for t in now}
    for at, r in enumerate(order):
        verb, which = r.split(':')
        if UNCHANGED in json.dumps(answers[at]): continue
        if verb in ('f', 'fs'):
            for t in TOPICS[which]: now.add(t); asked[t] = at
            named |= {{'X': 'X', 'T': 'X', 'W': 'X.>'}.get(which, 'X')} | ({'team'} if which == 'X+team' else set())
        elif verb in ('u', 'us'):
            if which == 'all': gone = set(now)
            elif which == 'W': gone = {'X.>'} | ({'X'} - named)
            else: gone = {'X'}
            now -= gone; named -= gone
        else:
            gone = {'X.>'} | ({'X'} - named) if which == 'W' else {'X'}
            if verb == 'old': gone = {t for t in gone if asked.get(t, -1) < 0}
            now -= gone; named -= gone
    return now
def key(p): return (tuple(p['order']), p['end'], p['begin'])
def ends(p): return frozenset(map(one, p['followed']))
for name in sorted({n.rsplit('-', 1)[0] for n in sets}):
    if len(sys.argv) > 2 and name not in sys.argv[2:]: continue
    head, base = ({key(p): p for p in sets[f'{name}-{t}']} for t in ('head', 'base'))
    both = [k for k in base if k in head and 'failed' not in base[k] and 'failed' not in head[k]]
    print(f'== {name}: plays base {len(base)}, head {len(head)}; not played base {sum("failed" in p for p in base.values())}, head {sum("failed" in p for p in head.values())}; compared {len(both)}')
    for t, s in (('base', base), ('head', head)):
        for w, c in collections.Counter(p['failed'][:160] for p in s.values() if 'failed' in p).most_common(4): print(f'   not played on {t}: {c} x {w}')
    differ = [k for k in both if ends(base[k]) != ends(head[k])]
    lacks = [k for k in differ if ends(base[k]) - ends(head[k])]
    more = [k for k in differ if ends(head[k]) - ends(base[k])]
    print(f'   other end: {len(differ)}; head lacks a topic {len(lacks)}; base lacks a topic {len(more)}')
    for label, s in (('head lacks', lacks), ('base lacks', more)):
        c = collections.Counter()
        for k in s:
            h, b = (ends(s2[k]) == frozenset(rule(s2[k])) for s2 in (head, base))
            c[(k[1], 'both as the rule' if h and b else 'head as the rule' if h else 'base as the rule' if b else 'neither')] += 1
        for (end, who), n in sorted(c.items()): print(f'      {label} | {end:6} | {who:16} | {n}')
    wrong = {t: [k for k in both if ends(s[k]) != frozenset(rule(s[k]))] for t, s in (('base', base), ('head', head))}
    print(f'   against the order of the calls: base differs in {len(wrong["base"])}, head in {len(wrong["head"])}')
    told = {t: sum(base[k]['answers'] != head[k]['answers'] for k in both) for t in ('x',)}
    print(f'   other answers: {told["x"]}')
    split = {t: [k for k in both if set(s[k]['followed']) != set(s[k]['saved'])] for t, s in (('base', base), ('head', head))}
    print(f'   session and saved list differ: base {len(split["base"])}, head {len(split["head"])}')
    json.dump({'lacks': [[base[k], head[k]] for k in lacks], 'more': [[base[k], head[k]] for k in more], 'wrongHead': [[base[k], head[k]] for k in wrong['head']]}, open(f'/legion/scratch/tmp/impl/onequeue/cmp-{name}.json', 'w'))
