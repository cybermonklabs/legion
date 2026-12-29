"""pairedlists.py <list-targets.json> <out.jsonl> <port of main> <port of the head> [<limit in ms> <number of lists>]: the lists by turns on main and on the head, three timed reads after one that is not, each list at its slowest read and past time. The timed half of 5-stored-counts.trial.py, for the Job.
It ends with no result where a read is no 200, an answer changes, or main and the head answer otherwise.
With a limit it ends 4 where the median list of the head is above it, after every read is written and the result printed, and 1 where the lists are not of that number. Without one it judges nothing."""
import json, sys, time, urllib.request as r
targets, out, MAIN, HEAD = [t for t in json.load(open(sys.argv[1])) if '%' not in t.get('at', '')], open(sys.argv[2], 'w'), sys.argv[3], sys.argv[4]; began, held = time.time(), []
def stop(why): print('PAIRED ENDS WITHOUT A RESULT:', why, flush=True); sys.exit(1)
def get(port, path):
    with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': 'alice'}), timeout=60) as a: return a.status, a.read()
half = lambda v: (sorted(v)[(len(v) - 1) // 2] + sorted(v)[len(v) // 2]) / 2
if not targets: stop('no list')
for t in targets:
    ms, body, name = {MAIN: [], HEAD: []}, {}, f"{t.get('shape', t['target'][:80])}, {t.get('at', '')}"
    try:
        for turn in range(4):
            for port in ((MAIN, HEAD) if turn % 2 else (HEAD, MAIN)):
                at = time.time(); status, text = get(port, t['target']); took = (time.time() - at) * 1000
                if status != 200 or body.setdefault(port, text) != text: stop(f'{name}: {status}, or another answer than before')
                if turn: ms[port].append(took)
    except OSError as e: stop(f'{name}: {type(e).__name__} {e}')
    if body[MAIN] != body[HEAD]: stop(f'{name}: main and the head answer otherwise')
    one = dict(shape=t.get('shape', name), at=t.get('at', ''), main=ms[MAIN], head=ms[HEAD], bytes=len(body[HEAD])); held.append(one); out.write(json.dumps(one) + '\n'); out.flush(); print('PAIRED', name, '| main', [round(x) for x in ms[MAIN]], '| head', [round(x) for x in ms[HEAD]], '|', one['bytes'], 'bytes', flush=True)
slow = lambda side: {s: max(max(h[side]) for h in held if h['shape'] == s) for s in {h['shape'] for h in held}}; head, main = slow('head'), slow('main')
print(f"PAIRED RESULT {len(held)} reads of {len(head)} lists: the median list {half(list(head.values())):.1f} ms on the head, {half(list(main.values())):.1f} on main | slowest {max(head, key=head.get)[:60]} {max(head.values()):.0f} ms on the head, {max(main, key=main.get)[:60]} {max(main.values()):.0f} on main | alike in all | {time.time() - began:.0f} s", flush=True)
out.close()
if len(sys.argv) > 5:
    limit, wanted, middle = float(sys.argv[5]), int(sys.argv[6]), half(list(head.values()))
    if len(head) != wanted: stop(f'{len(head)} lists, not {wanted}')
    print(f"PAIRED VERDICT the median list of the head, {middle:.1f} ms, is {'above' if middle > limit else 'not above'} {limit:.0f}: {'the numbers go to the parent, and nothing more is measured' if middle > limit else 'the lookups stay as they are'}", flush=True); sys.exit(4 if middle > limit else 0)
