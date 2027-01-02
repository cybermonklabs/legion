"""moves.py <artifacts.tar.gz>: how each text's page spelling reads back, from the base to the head.

An id repeats in the 113,587 texts, never inside one part, so a text is its part and its id.
"""
import tarfile, json, sys, collections, os
sys.path.insert(0, '/legion/scratch/tmp/pw/bundle')
from judge import same
KEY = lambda r: None if not r.get('g') else same(r.get('pm'), r.get('wback'))
verdict, texts = {'base': {}, 'head': {}}, {}
with tarfile.open(sys.argv[1], 'r|gz') as tar:
    for member in tar:
        parts = member.name.split('/')
        side = parts[-2] if len(parts) > 1 else ''
        if side not in verdict or not member.isfile(): continue
        for line in tar.extractfile(member):
            r = json.loads(line)
            v, id = KEY(r), (parts[-1], r['id'])
            assert id not in verdict[side], id
            verdict[side][id] = v
            if v != 'same': texts[side, id] = (r['md'], r.get('w'))
c = collections.Counter(); moved = collections.defaultdict(list)
for id, b in verdict['base'].items():
    h = verdict['head'].get(id)
    c[b, h] += 1
    if b != h: moved[b, h].append(id)
print({side: len(v) for side, v in verdict.items()})
for k, n in sorted(c.items(), key=str): print(n, *k)
for k in moved:
    if k[1] == 'same': continue
    print('==', *k)
    for id in sorted(moved[k], key=lambda i: len((texts.get(('head', i)) or texts.get(('base', i)) or ('',))[0])):
        md, w = texts.get(('head', id)) or texts.get(('base', id))
        print(*id, json.dumps(md)[:300], '->', json.dumps(w)[:300])
