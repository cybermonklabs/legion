"""stacks.py <log of go test>: the tests that had begun and not ended, and the goroutines of a dump that stand in this repository's code, alike ones together."""
import collections, re, sys
T = open(sys.argv[1], errors='replace').read(); begun = re.findall(r'^=== RUN +(\S+)$', T, re.M); ended = set(re.findall(r'^ *--- (?:PASS|FAIL|SKIP): (\S+)', T, re.M)); paused = set(re.findall(r'^=== PAUSE +(\S+)$', T, re.M)); cont = set(re.findall(r'^=== CONT +(\S+)$', T, re.M))
for t in begun:
    if t not in ended: print('OPEN', t, 'waits for its turn' if t in paused - cont else 'runs')
G = collections.OrderedDict()
for part in re.split(r'\n\n', T):
    m = re.match(r'(?:.*\n)*?goroutine (\d+)(?: gp=\S+ m=\S+(?: mp=\S+)?)? \[([^\]]+)\]:\n((?:.*\n?)*)', part)
    if not m or 'sjawhar/envoy' not in m[3]: continue
    f = [(a.split('(0x')[0].replace('github.com/sjawhar/envoy/internal/dispatch/', ''), re.sub(r'.*/(packages/envoy/|envoy/)?internal/dispatch/', '', b.strip()).split(' +0x')[0]) for a, b in re.findall(r'^(\S.*)\n\t(\S.*)$', m[3], re.M)]
    own = [x for x in f if 'sjawhar' not in x[0] and ('dispatch' not in x[0]) and re.search(r'\.go:\d+', x[1]) and not x[1].startswith('/')]
    k = tuple(own[:14]) or tuple(f[:6]); G.setdefault(k, []).append((m[1], m[2], f[0][0]))
print('GOROUTINES in own code:', sum(map(len, G.values())), 'in', len(G), 'places')
for k, v in sorted(G.items(), key=lambda kv: -len(kv[1]))[:45]:
    print('STACK', len(v), 'x', collections.Counter(re.sub(r'\d+ minutes', 'N minutes', x[1]) for x in v).most_common(2), 'in', v[0][2][:90])
    for a, b in k: print('     ', a[-110:], b[-90:])
