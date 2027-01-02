"""recount.py <judge.py's directory>: run it where the two .jsonl.gz files are."""
import gzip, json, sys, collections
sys.path.insert(0, sys.argv[1]); from judge import same
rows = lambda p: [json.loads(l) for l in gzip.open(p, 'rt')]
a, b = rows('wrong-head.jsonl.gz'), rows('wrong.tree.jsonl.gz')
print(len(a), len(b), 'rows;', len({r['id'] for r in a}), 'ids;', len({(r['id'], r['md']) for r in a}), 'by id and text; same order:', all(x['id'] == y['id'] and x['md'] == y['md'] for x, y in zip(a, b)))
old = {(r['id'], r['md']): r['v'] for r in a}
print('by id and text', collections.Counter((old[r['id'], r['md']], same(r.get('pm'), r.get('wback'))) for r in b))
byid = {r['id']: r['v'] for r in a}
print('by id alone   ', collections.Counter((byid[r['id']], same(r.get('pm'), r.get('wback'))) for r in b))
