"""sparse.py <targets.json> <out.jsonl> <port of the base> <port of the commit>: the lists where few issues or none changed, whole requests by turns, three after one that is not timed. One that looks slower is read again by steady.py. Ends 1 where an answer differs or a list is slower."""
import json, sys, time, urllib.request as r
from steady import said, steady
targets, out, BASE, FORM = [t for t in json.load(open(sys.argv[1])) if '%' in t['at']], open(sys.argv[2], 'w'), sys.argv[3], sys.argv[4]; bad, unlike, looks = [], 0, 0; mid = lambda v: sorted(v)[len(v) // 2]
def get(port, path):
    began = time.time()
    with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': 'alice'}), timeout=60) as a: body = a.read(); assert a.status == 200; return (time.time() - began) * 1000, body
for t in targets:
    ms, body = {BASE: [], FORM: []}, {}
    for turn in range(4):
        for port in ((BASE, FORM) if turn % 2 else (FORM, BASE)):
            took, text = get(port, t['target']); body[port] = text
            if turn: ms[port].append(took)
    one = dict(shape=t['shape'], at=t['at'], base=ms[BASE], form=ms[FORM], same=body[BASE] == body[FORM]); unlike += not one['same']
    if mid(ms[FORM]) > max(ms[BASE]) + 1 and min(ms[FORM]) > mid(ms[BASE]):
        looks += 1; s = steady(lambda: get(BASE, t['target'])[0], lambda: get(FORM, t['target'])[0]); one['steady'] = s; print(f"SPARSE {t['shape']} | {t['at']} | {said(s)}", flush=True); s['slower'] and bad.append((t['shape'], t['at'], round(s['gap'], 1)))
    out.write(json.dumps(one) + '\n'); out.flush()
print(f"SPARSE RESULT {len(targets)} reads with 0, 2.94 or 4% changed: answers {'all alike' if not unlike else f'{unlike} NOT ALIKE'} | {looks} looked slower at three reads, {len(bad)} are at ten: {bad}"); sys.exit(1 if bad or unlike else 0)
