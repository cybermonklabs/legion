# usage: told-control.py <runner log>   how many last-word subscribes were answered as followed, whether one planted loss is found, and which orders only the base loses
import sys, collections, copy
log = sys.argv[1]
ns = {}
sys.argv = ['told.py', log, 'no-such-set']
exec(open('/legion/scratch/tmp/impl/onequeue/driver/told.py').read(), ns)
sets, last_word, told, one = ns['sets'], ns['last_word'], ns['told'], ns['one']
key = lambda p: (tuple(p['order']), p['end'], p['begin'])


def count(plays):
    words, missing = collections.Counter(), collections.Counter()
    for p in plays:
        have = {one(t) for t in p['followed']}
        for t, at in last_word(p).items():
            w = told(p, t, at).split(':')[0]
            words[w] += 1
            if t not in have: missing[w] += 1
    return words, missing


for name in sorted({n.rsplit('-', 1)[0] for n in sets}):
    base, head = sets[name + '-base'], {key(p): p for p in sets[name + '-head']}
    words, missing = count(base)
    print(name, '| base, last word a subscribe:', dict(words))
    print('     missing on the base:', dict(missing))
    planted = copy.deepcopy(base)
    for p in planted:
        hit = [t for t, at in last_word(p).items() if told(p, t, at) == 'answered as followed' and t in {one(x) for x in p['followed']}]
        if hit:
            p['followed'] = [x for x in p['followed'] if one(x) != hit[0]]
            break
    print('     with one planted loss:', dict(count(planted)[1]))
    print('     missing with the queue:', dict(count(head.values())[1]))
    only, orders = collections.Counter(), set()
    for p in base:
        have, there = ({one(t) for t in q['followed']} for q in (p, head[key(p)]))
        for t, at in last_word(p).items():
            if t not in have and t in there:
                only[(p['end'], told(p, t, at).split(':')[0])] += 1
                orders.add(key(p))
    print('     missing on the base alone:', len(orders), 'orders', {' / '.join(k): v for k, v in only.items()})
