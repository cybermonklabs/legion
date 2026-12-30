"""truth.py <same.jsonl of the 368, with the server exact> <old pairs.json or none> <time.jsonl of the 168 by exact> <head>:<time.jsonl of the 168> ...: on the filled database, every answer of every head against the reference build, byte for byte. It decides whether a head answers right."""
import collections, json, sys
same, old, reference, heads = sys.argv[1], sys.argv[2], sys.argv[3], dict(a.split(':', 1) for a in sys.argv[4:]); broken = []
key = lambda x: (x['at'], x['shape'], x['words'], x['query']); pairs = list(map(json.loads, open(same)))
if len(pairs) != 368 or len({key(x) for x in pairs}) != 368: broken.append(f'{len(pairs)} searches of real words, not 368')
for name in ('exact', *heads):
    failed = [key(x) for x in pairs if x['status'].get(name) != 200 or name in x['degraded']]; failed and (broken.append(f'{name} gives {len(failed)} searches of real words no whole answer'), print(f'TRUTH {name}: {len(failed)} searches of real words are no 200 or degraded: {failed[:3]}'))
for name in heads:
    unlike = [key(x) for x in pairs if not x['sha'].get('exact') or x['sha'].get(name) != x['sha']['exact']]; print(f'TRUTH {name}: {len(pairs) - len(unlike)} of {len(pairs)} searches of real words as the reference build answers them; others {unlike[:3]}'); unlike and broken.append(f'{name} answers {len(unlike)} searches of real words otherwise')
if old != 'none':
    was = {key(x): x['exact'] for x in json.load(open(old))}; moved = [key(x) for x in pairs if was.get(key(x)) != x['sha'].get('exact')]; print(f'TRUTH reference: {len(pairs) - len(moved)} of {len(pairs)} as on the old database; others {moved[:3]}'); moved and broken.append(f'the reference moved in {len(moved)}')
def answers(path):
    held = collections.defaultdict(set)
    for x in map(json.loads, open(path)): held[x['n']].add((str(x['status']), x['sha'], bool(x['degraded'])))
    return held
right = answers(reference)
if len(right) != 168 or any(len(v) != 1 or min(v)[0] != '200' or min(v)[2] for v in right.values()): broken.append('the reference build did not answer 168 searches in one way')
for name, path in heads.items():
    held = answers(path); unlike = sorted((n for n in right if held.get(n) != right[n]), key=int); print(f'TRUTH {name}: {len(right) - len(unlike)} of {len(right)} replayed searches as the reference build answers them, in every pass; others {unlike[:12]}'); unlike and broken.append(f'{name} answers {len(unlike)} replayed searches otherwise')
print('TRUTH VERDICT', 'fail: ' + '; '.join(broken) if broken else 'pass'); sys.exit(1 if broken else 0)
