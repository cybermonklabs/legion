"""stepdiff.py <before.json> <after.json> <name>: which of the answers changed in a step, and in which members of which hits."""
import collections, json, re, sys
a, b = (json.load(open(f)) for f in sys.argv[1:3]); name = sys.argv[3]; load = lambda t: json.loads(re.sub(r',\s*}', '}', t)); unlike = [k for k in a if a[k] != b[k]]; print(f'STEP {name}: {len(a) - len(unlike)} of {len(a)} answers alike, {len(unlike)} differ')
shapes, what, seen = collections.Counter(), collections.Counter(), 0
for k in unlike:
    shapes[k.split(' | ')[1]] += 1; x, y = load(a[k][1]), load(b[k][1]); top = [m for m in sorted(set(x) | set(y)) if m != 'results' and x.get(m) != y.get(m)]
    ids = lambda z: {(r['kind'], r['id']): (i, r) for i, r in enumerate(z.get('results') or [])}; p, q = ids(x), ids(y); gone, new = [h for h in p if h not in q], [h for h in q if h not in p]; members = collections.Counter(m for h in p if h in q for m in set(p[h][1]) | set(q[h][1]) if p[h][1].get(m) != q[h][1].get(m))
    for m in top: what['top ' + m] += 1
    for h in gone: what['gone ' + h[0]] += 1
    for h in new: what['new ' + h[0]] += 1
    for m in members: what['member ' + m] += 1
    if seen < 6: seen += 1; print(f"STEP {name} | {k} | top {[(m, str(x.get(m))[:40], str(y.get(m))[:40]) for m in top]} | gone {gone[:4]} new {new[:4]} | members {dict(members)} | " + ' ; '.join(f"{h} {m}: {str(p[h][1].get(m))[:70]!r} to {str(q[h][1].get(m))[:70]!r}" for h in list(p)[:50] if h in q for m in sorted(set(p[h][1]) | set(q[h][1])) if p[h][1].get(m) != q[h][1].get(m))[:700])
if unlike: print(f'STEP {name} shapes {dict(shapes)} | what {dict(what)}')
