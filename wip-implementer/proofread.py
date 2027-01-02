import glob, re, sys, os, collections
def secs(s):
    m = re.fullmatch(r'(-?)(?:(\d+)m)?([\d.]+)(ns|µs|us|ms|s)', s)
    if not m: return float('nan')
    v = float(m[3]) * {'ns': 1e-9, 'µs': 1e-6, 'us': 1e-6, 'ms': 1e-3, 's': 1}[m[4]] + 60 * int(m[2] or 0)
    return -v if m[1] else v
name = sys.argv[1]
d = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'art-' + name)
tot = collections.Counter()
for p in sorted(glob.glob(d + '/**/test.log', recursive=True)):
    t = open(p, errors='replace').read().replace('\x16', '')
    if 'PROOF' not in t and 'TestAKilledHeads' not in t: continue
    target = re.search(r'(killed_head_\d+_test|dispatch_twobuild_\w+?_test(?:/shard_\d+)?)', p)
    res = re.search(r'^--- (PASS|FAIL): TestAKilledHeads\w+ \(([\d.]+s)\)', t, re.M)
    k = re.search(r'PROOF killed=(\S+) released=\+(\S+) restarted=\+(\S+) publisher_again_by=\+(\S+)', t)
    pubs = collections.defaultdict(list)
    for m in re.finditer(r'PROOF publish (\S+) sender=(.*?) msgID=(\S+) at=\S+ after_kill=(\S+) duplicate=(\w+)', t):
        pubs[m[3]].append((m[2], secs(m[4]), m[5], m[1]))
    arr = collections.defaultdict(list)
    for m in re.finditer(r'PROOF arrival (\S+) sender=(.*?) from=(\S+) at=\S+ after_kill=(\S+)', t):
        arr[m[1]].append((m[2], m[3], secs(m[4])))
    dbl = {i: v for i, v in pubs.items() if len(v) > 1}
    tot[(res[1] if res else 'NO RESULT')] += 1
    tot['with doubled'] += bool(dbl)
    print(f"{target[1] if target else p}: {res[1] if res else 'NO RESULT'} {res[2] if res else ''} | messages {len(pubs)}, doubled {len(dbl)}" + (f" | released +{secs(k[2])*1e3:.1f}ms restarted +{secs(k[3]):.2f}s publisher_again_by +{secs(k[4]):.2f}s" if k else ' | no PROOF killed line'))
    for m in re.findall(r'^\s+\S+_test\.go:\d+: (?!PROOF).*(?:publishes of|deadline exceeded).*$', t, re.M)[:2]: print('    ', m.strip()[:300])
    for i, v in dbl.items():
        print('   doubled', i)
        for s, a, dup, key in v: print(f'      publish by {s} at {a:+.4f}s duplicate={dup} key={key}')
        for key in {x[3] for x in v}:
            for s, f, a in arr.get(key, []): print(f'      arrival {s} from {f} at {a:+.4f}s key={key}')
print(name, dict(tot))
