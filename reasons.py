"""reasons.py <log of go test -v> <name>: of each top-level test that failed, what it and its subtests said last before they failed, and the order in which its subtests started. go test -v mixes the lines of parallel tests; each line belongs to the test that the last === or --- line before it names."""
import collections, re, sys
log, name = sys.argv[1:3]; said = collections.defaultdict(list); began = collections.defaultdict(list); failed = []; now = None; dull = re.compile(r'READ COST|VERSION READS|arm keeps \d+ windows|breaks distance order at 0|counted runs of the meaning|tables derived from|derived the present|vacuumed the derived'); skip = re.compile(r'level=(INFO|WARN|DEBUG)|storetest: |cloned from|^\s*$')
for l in open(log, errors='replace'):
    l = l.rstrip('\n'); m = re.match(r'=== (RUN|NAME|CONT|PAUSE)\s+(\S.*)', l)
    if m:
        now = m[2].strip()
        if m[1] == 'RUN' and '/' in now: began[now.split('/')[0]].append(now.split('/', 1)[1])
        continue
    m = re.match(r'\s*--- (PASS|FAIL|SKIP): (\S+) ', l)
    if m:
        if m[1] == 'FAIL' and '/' not in m[2]: failed.append(m[2])
        now = m[2]; continue
    if now and not skip.search(l): said[now].append(l.strip())
for t in failed:
    if began[t]: print(f'  WHY {name} {t} ORDER {" > ".join(began[t])}'[:900])
    parts = [k for k in said if k == t or k.startswith(t + '/')]
    left = 6
    for k in parts:
        starts = [i for i, l in enumerate(said[k]) if re.match(r'\S+\.go:\d+: ', l) and not dull.search(l)] or [i for i, l in enumerate(said[k]) if re.match(r'\S+\.go:\d+: ', l)][-2:]
        for i in (starts[:2] + starts[2:][-1:])[:max(left, 0)]:
            left -= 1
            print(f'  WHY {name} {k}: {" ".join(said[k][i:i + 4])}'[:600])
    if not parts: print(f'  WHY {name} {t}: it said nothing')
