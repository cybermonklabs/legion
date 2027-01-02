import glob, json, os, re, statistics as st, sys
from datetime import datetime
here = os.path.dirname(os.path.abspath(__file__))
T = 'TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead'
def at(s): return datetime.fromisoformat(re.sub(r'(\.\d{6})\d*Z', r'\1+00:00', s)).timestamp()
def line(v): return f'n={len(v)} median={st.median(v):.2f} longest={max(v):.2f} shortest={min(v):.2f}' if v else 'none'
allof = {}
for name in sys.argv[1:]:
    sub, gap, fails, odd = [], [], [], []
    for p in sorted(glob.glob(f'{here}/art-{name}/**/test.log', recursive=True)):
        if 'cancelled_slot' not in p: continue
        t = open(p, errors='replace').read().replace('\x16', '')
        m = re.search(r'--- (PASS|FAIL): ' + T + r'/the_daemon_reads_the_removal_before_the_restoration \(([\d.]+)s\)', t)
        if not m: odd.append(p.split('/')[-2] + ' no result'); continue
        sub.append(float(m[2]))
        if m[1] == 'FAIL': fails.append(re.findall(r'^\s+\S+\.go:\d+: .*(?:gave up|want|got).*$', t, re.M)[:2])
        ev = []
        for l in re.findall(r'^\s*(\{"time":.*\})\s*$', t, re.M):
            try: ev.append(json.loads(l))
            except ValueError: pass
        ev = list({json.dumps(e, sort_keys=True): e for e in ev}.values()); ev.sort(key=lambda e: at(e['time']))
        pub = [e for e in ev if e['msg'] == 'outbox notice published' and e.get('kind') == 'task-finished']
        if not pub: odd.append(p.split('/')[-2] + ' no notice'); continue
        end = [e for e in ev if e['msg'] == 'supervise: a turn ended' and at(e['time']) > at(pub[0]['time'])]
        if not end: odd.append(p.split('/')[-2] + ' no turn end'); continue
        gap.append(at(end[0]['time']) - at(pub[0]['time']))
    print(f'{name}: (a) subtest {line(sub)} | (b) gap {line(gap)} | failed {len(fails)} {fails[:3]} | unread {odd}')
    k = name[:2]; a, b = allof.setdefault(k, ([], [])); a += sub; b += gap
for k, (a, b) in allof.items(): print(f'{k} together: (a) {line(a)} | (b) {line(b)}')
if {'sh', 'sm'} <= set(allof) and all(allof['sh']) and all(allof['sm']):
    for i, w in enumerate('ab'): print(f'({w}) median head/main = {st.median(allof["sh"][i]) / st.median(allof["sm"][i]):.3f}')
