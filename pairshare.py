"""pairshare.py <out.jsonl of one.py> <records.tsv> <step> <all|none> <program>...: how many of the searches that asked for this step ended it well, for each of these programs and each round. all: at least 95 of 100 in each counted round, or the lane does not count. none: not one."""
import collections, json, sys
reads = [{'group': 'row', **json.loads(l)} for l in open(sys.argv[1])]; step, want, names = sys.argv[3], sys.argv[4], sys.argv[5:]; held = {}
for line in open(sys.argv[2]):
    id, _, _, _, steps = line.rstrip('\n').split('\t')
    held[id] = [] if steps in ('', '\\N') else [s.get('outcome', '?') for s in json.loads(steps.replace('\\\\', '\\')) if s['name'] == step]
bad = False
for name in names:
    mine = [x for x in reads if x['server'] == name]; known = [x for x in mine if x['search'] in held]; asked = [x for x in known if held[x['search']]]
    if len(known) < .98 * len(mine) or not asked: print(f'PROVES NOTHING: {name} has {len(known)} records for {len(mine)} searches, {len(asked)} of them asked for {step}'); bad = True; continue
    well = lambda x: 'ok' in held[x['search']]
    if len(known) < len(mine): print(f'SHARE {name}: {len(mine) - len(known)} of {len(mine)} searches have no record and are not in the shares')
    for turn in sorted({x['turn'] for x in mine}):
        now = [x for x in asked if x['turn'] == turn]
        if not now: print(f'PROVES NOTHING: in round {turn} no search of {name} asked for {step}'); bad |= turn > 0; continue
        n = sum(map(well, now)); holds = n >= .95 * len(now) if want == 'all' else n == 0; bad |= turn > 0 and not holds
        print(f"SHARE {name}, round {turn}{'' if turn else ', not counted'}: {n} of {len(now)} searches that asked for {step} got it, {n / len(now):.1%}: {'HOLDS' if holds else 'DOES NOT HOLD'}")
    without = collections.Counter((x['group'], x['n']) for x in asked if not well(x)); print(f"SHARE {name}: outcomes {dict(collections.Counter(o for x in asked for o in held[x['search']]))}; searches that never asked: {len({(x['group'], x['n']) for x in known if not held[x['search']]})}; without one, by search: {dict(sorted((f'{g} {n}', c) for (g, n), c in without.items())[:12]) if want == 'all' else f'{len(without)} searches, {sum(without.values())} times'}")
print('THE LANE DOES NOT COUNT by the share of second connections' if bad else f'SHARE HOLDS for {names}'); sys.exit(bad)
