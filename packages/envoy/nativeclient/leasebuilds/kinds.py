# kinds.py LOG [BEFORE]: each kind of stop with its count, its two shortest orders whole and the seeds of the rest. With
# the log of the same seeds on an earlier part, the kinds that only the present part has come first.
import re, sys
names = (('01a2a80a-e8ad-7241-9081-1218b905fdad other', 'B'), ('01a2a80a-e8ad-7241-9081-1218b905bbb0 other', 'C'), ('01a2a80a-e8ad-7241-9081-1218b905ccc0 other', 'D'),
         ('01a2a80a-e8ad-7241-9081-1218b905fe01 process-1', 'me'), ('01a2a80a-e8ad-7241-9081-1218b905fe01 process-0', 'TWIN'), ('01a2a80a-e8ad-7241-9081-1218b905fe01', 'me'))

def kinds(path):
    text = open(path, errors='replace').read()
    for long, short in names: text = text.replace(long, short)
    found = {}
    for m in re.finditer(r'^EACH ([^\n]*)\n(.*?)\nEND$', text, re.M | re.S):
        lines = [x.strip()[:100] for x in m[2].split('\n')]
        at = next((i for i, x in enumerate(lines) if 'WRONG' in x), len(lines) - 1)
        seed = re.search(r'= seed (\d+)', m[2])
        found.setdefault(m[1], []).append((lines[:at + 1], seed[1] if seed else '?'))
    return found

now = kinds(sys.argv[1]); before = kinds(sys.argv[2]) if len(sys.argv) > 2 else None
is_new = lambda kind: before is not None and kind not in before
for kind in sorted(now, key=lambda k: (not is_new(k), -len(now[k]))):
    orders = sorted(now[kind], key=lambda o: len(o[0]))
    was = '' if before is None else f", {len(before.get(kind, []))} on the part before" + (' (ONLY THE PRESENT PART)' if is_new(kind) else '')
    print(f"\n######## {len(orders)} times{was}: {kind}")
    for lines, seed in orders[:2]: print(f"-- seed {seed}, {len(lines)} lines"); print('\n'.join(lines if len(lines) <= 90 else lines[:30] + ['...'] + lines[-60:]))
    if orders[2:]: print('-- the other seeds:', ' '.join(sorted({s for _, s in orders[2:]}))[:1500])
if before is not None:
    print('\n######## only on the part before:', '; '.join(f'{len(v)} times {k}' for k, v in before.items() if k not in now) or 'nothing')
print('\nkinds:', len(now), 'stops:', sum(map(len, now.values())))
