"""passshare.py <tables.tsv> <lane.jsonl> <side>: for each pass of one side, the share of the touched blocks that came from outside the shared buffers, for the groups of tables that a past-time search reads, and the pass's times"""
import collections, json, math, re, sys
at = collections.defaultdict(dict)
for line in open(sys.argv[1]): label, table, *n = line.rstrip('\n').split('\t'); at[label][table] = list(map(int, n))
took = collections.defaultdict(list); bad = collections.Counter()
for o in map(json.loads, open(sys.argv[2])): took[o['turn']].append(o['ms']); bad[o['turn']] += o['status'] != 200 or o['degraded']
VECTORS = re.compile(r'^(meaning_vectors|embeddings)'); passes = sorted({int(l.split('-')[0]) for l in at})
if not passes: print('PROVES NOTHING: no pass was counted'); sys.exit(2)
def told(read, hit): return f'{read:,} of {read + hit:,} blocks from disk, {100 * read / max(1, read + hit):.1f} %'
for p in passes:
    a, b = at.get(f'{p}-before'), at.get(f'{p}-after')
    if not a or not b: print('PROVES NOTHING: pass', p, 'was not counted whole'); sys.exit(2)
    d = {t: [y - x for x, y in zip(a.get(t, [0] * 8), v)] for t, v in b.items()}; io = {t[5:]: d.pop(t) for t in list(d) if t.startswith('(io) ')}; part = lambda ts, ks: tuple(sum(d[t][k + w] for t in ts for k in ks) for w in (0, 1)); ms = sorted(took[p]); q = lambda f: ms[min(len(ms) - 1, math.ceil(len(ms) * f) - 1)]
    print(f"PASS {p}{' (not counted)' if p == 0 else ''} {sys.argv[3]}: {len(ms)} searches, middle {q(.5)}, p95 {q(.95)}, p99 {q(.99)} ms, failed or degraded {bad[p]}")
    print('  documents, out-of-row words:', told(*part(['document_search'], (4, 6)))); print('  vectors, rows, indexes and out-of-row values:', told(*part([t for t in d if VECTORS.match(t)], (0, 2, 4, 6)))); print('  all tables:', told(*part(list(d), (0, 2, 4, 6))))
    for k, (reads, blocks, us, *_) in io.items():
        if reads: print(f'  {k}: {reads:,} reads of {blocks:,} blocks, {us / 1000:,.0f} ms of waiting, {us / 1000 / blocks:.3f} ms a block' + ('' if us else ' (track_io_timing is off)'))
    whole = collections.defaultdict(lambda: [0, 0])
    for t in d:
        r, h = part([t], (0, 2, 4, 6)); name = re.sub(r'(_p?\d+|_part\w*)$', '', t) if VECTORS.match(t) else t; whole[name][0] += r; whole[name][1] += h
    for t in sorted(t for t in d if t.startswith('meaning_vectors') and sum(part([t], (0, 2, 4, 6)))):
        print(f'  {t}: rows', told(*part([t], (0,))) + '; indexes', told(*part([t], (2,))) + '; out-of-row', told(*part([t], (4, 6))))
    print('  most from disk:', '; '.join(f'{t} {told(r, h)}' for t, (r, h) in sorted(whole.items(), key=lambda kv: -kv[1][0])[:7]))
