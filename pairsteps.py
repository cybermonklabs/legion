"""pairsteps.py <out.jsonl of one.py> <records.tsv> <step>: the program's own time of that step, pair by pair, in the counted rounds. The first program of the file is the earlier form."""
import collections, json, statistics as st, sys
reads = [json.loads(l) for l in open(sys.argv[1])]; want = sys.argv[3]; first = reads[0]['server']; held = {}
for line in open(sys.argv[2]):
    id, _, total, _, steps = line.rstrip('\n').split('\t')
    if steps not in ('', '\\N'): held[id] = [s['us'] / 1000 for s in json.loads(steps.replace('\\\\', '\\')) if s['name'] == want]
counted = [x for x in reads if x['turn'] and x['status'] == 200]; T = collections.defaultdict(dict)
for x in counted:
    if held.get(x['search']): T[x['group'], x['n'], x['turn']][x['server']] = sum(held[x['search']])
names = list(dict.fromkeys(x['server'] for x in counted)); known = sum(x['search'] in held for x in counted)
print(f'STEP {want}: {known} of {len(counted)} counted answers have their record, {sum(len(v) for v in T.values())} hold the step')
if known < .98 * len(counted): sys.exit('PROVES NOTHING: too many answers have no record')
for other in [n for n in names if n != first]:
    d = [v[first] - v[other] for v in T.values() if first in v and other in v]
    if not d: sys.exit(f'PROVES NOTHING: no pair of {first} and {other} holds the step')
    a, b = [v[first] for v in T.values() if first in v and other in v], [v[other] for v in T.values() if first in v and other in v]; q = st.quantiles(d, n=4) if len(d) > 1 else [d[0]] * 3
    print(f'STEP {want}: {other} saves {st.median(d):.1f} ms beside {first} in the median of {len(d)} pairs, half of them between {q[0]:.1f} and {q[2]:.1f}, faster in {sum(x > 0 for x in d)}; medians {st.median(a):.1f} and {st.median(b):.1f} ms')
