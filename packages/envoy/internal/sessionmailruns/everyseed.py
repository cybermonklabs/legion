# everyseed.py pack PREFIX: one line with the first complaint of every seed of PREFIX, packed, for the log of a job.
# everyseed.py LOG_A LOG_B [N]: the same seeds in two such logs: how many complain only in A, only in B and in both, and each first complaint that a
# seed has in B alone or in A alone, with its number of runs and N seeds.
import base64, collections, glob, json, re, sys, zlib
NUMBERS = re.compile(r'[0-9]+(\.[0-9]+)?(e-?[0-9]+)?(ms|µs|h|m|s)*|[0-9a-f]{32}')
def kind(said): return said if said.startswith('goes round') else re.sub(r'(?:map)?\[[^\]]*\]', '[..]', NUMBERS.sub('#', said).replace(' new start', ' start'))
def pack(prefix):
    first, kinds = {}, ['']
    for f in sorted(glob.glob(prefix + '.*.tsv')):
        for l in open(f, errors='replace'):
            name, what, words = l.rstrip('\n').split('\t')[:3]; seed = int(re.match(r'[a-z]+_(\d+)', name)[1]); said = json.loads(words) or ['']
            k = kind(said[0]) if what.startswith('broken') else ''
            if k not in kinds: kinds.append(k)
            first[seed] = kinds.index(k)
    raw = json.dumps(kinds).encode() + b'\n' + b''.join(first.get(s, 65535).to_bytes(2, 'big') for s in range(max(first, default=-1) + 1))
    print('EVERY SEED', prefix.rsplit('/', 1)[-1], base64.b64encode(zlib.compress(raw, 9)).decode())
def read(log):
    out = {}
    for l in open(log, errors='replace'):
        m = re.search(r'EVERY SEED (\S+) (\S+)', l)
        if m:
            head, body = zlib.decompress(base64.b64decode(m[2])).split(b'\n', 1); kinds = json.loads(head)
            out[m[1]] = {i // 2: kinds[k] for i in range(0, len(body), 2) if (k := int.from_bytes(body[i:i + 2], 'big')) != 65535}
    return out
if sys.argv[1] == 'pack': pack(sys.argv[2]); sys.exit()
a, b = read(sys.argv[1]), read(sys.argv[2]); most = int(sys.argv[3]) if len(sys.argv) > 3 else 5
for name in a:
    x, y = a[name], b.get(name, {}); both = [s for s in x if s in y]
    print(f"## {name}: {len(both)} seeds in both; complain only in A {sum(bool(x[s]) and not y[s] for s in both)}, only in B {sum(bool(y[s]) and not x[s] for s in both)}, in both {sum(bool(x[s]) and bool(y[s]) for s in both)}")
    for title, p, q in (('B, where A holds or begins otherwise', y, x), ('A, where B holds or begins otherwise', x, y)):
        found = collections.defaultdict(list)
        for s in both:
            if p[s] and p[s] != q[s]: found[p[s]].append((bool(q[s]), s))
        print(f'# first complaints of {title}: {len(found)} kinds')
        for k, l in sorted(found.items(), key=lambda z: -len(z[1])): l.sort(); print(f"{len(l):6}, the other holds in {sum(not o for o, _ in l):5} | {k[:150]} | {' '.join(str(s) for _, s in l[:most])}")
