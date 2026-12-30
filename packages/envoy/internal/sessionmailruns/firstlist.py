# firstlist.py PREFIX: the runs of PREFIX in which mail came before the session's first list, counted by themselves: how many, how
# many with a complaint, and each kind of complaint beside its number in all other runs. A copy counts to them until fan-out
# has read the first list, 0.3 seconds after that is stored, and longer where the runs say that it waits without a list.
import collections, glob, gzip, json, multiprocessing, os, re, sys
NUMBERS = re.compile(r'[0-9]+(\.[0-9]+)?(e-?[0-9]+)?(ms|µs|h|m|s)*|[0-9a-f]{32}'); TIME = re.compile(r'\s*(-?\d+\.\d+)\s+(.*)')
def early(lines):
    new, first, stored = False, None, []
    waits = [l.split()[1] for l in lines if 'waits in the mailbox: there is no list' in l]
    for l in lines:
        m = TIME.match(l)
        if not m: continue
        t, s = float(m[1]), m[2]
        if s.startswith('list on ') and ' new ' in s: new = True
        elif first is None and re.match(r'list \d+(, on the connection before)?: stored ', s): first = t
        elif re.match(r'm\d+ is stored \(\w+\) as \d', s): stored.append((t, s.split()[0]))
    return waits + [x for t, x in stored if new and (first is None or t < first + 0.3)]
def one(f):
    group, cur, lines = {}, None, []
    def done():
        if early(lines): group[cur] = len(lines)
    for l in gzip.open(f, 'rt'):
        if l.startswith('=== RUN'):
            if cur: done()
            cur, lines = l.split()[2][2:], []
        else: lines.append(l)
    if cur: done()
    counts, inside, outside, seeds, wants = collections.Counter(), collections.Counter(), collections.Counter(), collections.defaultdict(list), {}
    for l in open(f[:-3] + '.tsv'):
        name, _, words = l.rstrip('\n').split('\t'); kinds = {NUMBERS.sub('#', w) for w in json.loads(words) or []}; here = name in group
        counts[('in' if here else 'out', bool(kinds))] += 1; (inside if here else outside).update(kinds)
        if here:
            for k in kinds: seeds[k].append((group[name], name))
    return counts, inside, outside, dict(seeds)
if __name__ == '__main__':
    prefix = sys.argv[1]; counts, inside, outside, seeds = collections.Counter(), collections.Counter(), collections.Counter(), collections.defaultdict(list)
    with multiprocessing.Pool(int(os.environ.get('SHARES') or os.cpu_count())) as pool:
        for c, i, o, s in pool.imap_unordered(one, [f for f in sorted(glob.glob(prefix + '.*.gz')) if not f.endswith('.runs.gz')]):
            counts += c; inside += i; outside += o
            for k, v in s.items(): seeds[k] = sorted(seeds[k] + v)[:3]
    a, b, c, d = (counts[x] for x in (('in', False), ('in', True), ('out', False), ('out', True)))
    print(f'#### mail from before the first list, {os.path.basename(prefix)}: {a + b} runs, {b} with a complaint; all other runs: {c + d}, {d} with a complaint')
    print('| Runs here | Other runs | Kind of complaint | Shortest seeds |\n| --- | --- | --- | --- |')
    for k, n in sorted(inside.items(), key=lambda x: (outside[x[0]] > 0, -x[1])):
        print(f"| {n} | {outside[k]} | {k[:230].replace('|', '/')} | {' '.join(re.search(r'_(\d+)/', x[1])[1] for x in seeds[k])} |")
    wants = {seeds[k][0][1]: k for k in inside if not outside[k]}
    for f in sorted(glob.glob(prefix + '.*.runs.gz')):
        for l in gzip.open(f, 'rt'):
            name, run = l.rstrip('\n').split('\t')
            if name in wants: print('RUN', 'before the first list only', name, run, sep='\t')
