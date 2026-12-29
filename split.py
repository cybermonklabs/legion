"""split.py <port> <targets.json> <paired.jsonl> <out.json> <out.txt> <list> ...: where the time of a list goes, at the past time where it was slowest: each statement of one request, the time outside them all, and the plan of each."""
import json, sys, urllib.request as r
port, targets, paired, out, text = sys.argv[1], json.load(open(sys.argv[2])), [json.loads(l) for l in open(sys.argv[3])], sys.argv[4], open(sys.argv[5], 'w'); mid = lambda v: sorted(v)[len(v) // 2]; kept = []
def get(p):
    with r.urlopen(r.Request(f'http://127.0.0.1:{port}{p}', headers={'Z-As': 'alice'}), timeout=900) as a: return a.read().decode(), a.headers.get('Z-Elapsed')
def busy(sent):
    """The time in which at least one statement ran: two at one moment count once."""
    total = end = 0
    for a, b in sorted((s['from'], s['from'] + s['ms']) for s in sent): total += max(0, b - max(a, end)); end = max(end, b)
    return total
for shape in sys.argv[6:]:
    worst = max((p for p in paired if p['shape'] == shape), key=lambda p: max(p['head'])); t = next(t for t in targets if t['shape'] == shape and t['at'] == worst['at']); reads = []
    for i in range(6):
        get('/_sent'); _, whole = get(t['target']); sent = json.loads(get('/_sent')[0]) or []
        if i: reads.append((float(whole), sent))
    if len({len(s) for _, s in reads}) != 1: sys.exit(f'PROVES NOTHING: {shape} sends {[len(s) for _, s in reads]} statements')
    get('/_sent'); get(t['target']); plans = json.loads(get('/_sent?plans=1')[0]) or []; n = len(plans)
    print(f"SPLIT {shape} | {t['at']} | whole {mid([w for w, _ in reads]):.0f} ms, in {n} statements {mid([busy(s) for _, s in reads]):.0f}, outside them {mid([w - busy(s) for w, s in reads]):.0f} | paired {max(worst['head']):.0f}", flush=True)
    text.write(f"\n######## {shape} | {t['at']} | {t['target']}\n")
    for i in range(n):
        ms = mid([s[i]['ms'] for _, s in reads]); print(f"SPLIT   {i + 1} of {n}: {ms:.1f} ms | {' '.join(plans[i]['sql'].split())[:90]}", flush=True)
        text.write(f"\n==== statement {i + 1} of {n}, {ms:.1f} ms in the middle of 5 reads\n{plans[i].get('whole', plans[i]['sql'])}\n---- EXPLAIN (ANALYZE, BUFFERS)\n{plans[i].get('plan', 'none: it is no select')}\n")
    kept.append(dict(shape=shape, at=t['at'], target=t['target'], whole=[w for w, _ in reads], outside=[w - busy(s) for w, s in reads], statements=[dict(sql=p.get('whole', p['sql']), plan=p.get('plan'), ms=[s[i]['ms'] for _, s in reads]) for i, p in enumerate(plans)]))
json.dump(kept, open(out, 'w'))
