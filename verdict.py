"""verdict.py: R6 on the measured workload, by the rules of c-past-reads-finish, Verification v41.
search <replay.json> <count.jsonl> <server> <together>:<time.jsonl>:<report.txt> ...: the lanes of one head
reads <past-time-reads.tsv> <matrix.jsonl or none> <server>: production's 12,107 reads, each with its own time or a measured one"""
import collections, csv, json, math, sys
at = lambda held, share: sorted(held)[max(0, math.ceil(len(held) * share) - 1)]
broken = []
def rule(name, held, limit, unit='ms'):
    ok = held <= limit; print(f"{'PASS' if ok else 'FAIL'} {name}: {held:,.0f} {unit}, at most {limit:,.0f}"); ok or broken.append(name); return ok
if sys.argv[1] == 'search':
    rows = {r['n']: r for r in json.load(open(sys.argv[2]))}; real = {n for n in rows if int(n) <= 1000}; server = sys.argv[4]
    count = {r['n']: r for r in map(json.loads, open(sys.argv[3]))}; short = []
    for n in sorted(real, key=int):
        c = count.get(n)
        if c is None or c['status'] != 200 or (c['total_by_words'] or 0) < c['by_words'] or c['union_known'] and (c['total'] or 0) < c['matching']:
            short.append(n); print(f"SHORT row {n}: " + ('not counted' if c is None else f"status {c['status']}, words {c['total_by_words']} of {c['by_words']}, union {c['total']} of {c['matching']}{'' if c['union_known'] else ' (not held to)'}"))
    rule('rows below their load', len(short), 0, 'rows'); print(f'ROWS {len(real)} of production, {len(rows) - len(real)} supplementary')
    lanes = [a.split(':') for a in sys.argv[5:]]
    if '8' not in [l[0] for l in lanes]: broken.append('the lane of 8 is not measured'); print('FAIL the lane of 8 is not measured')
    for together, path, text in lanes:
        reads = [r for r in map(json.loads, open(path)) if r['server'] == server and r['turn']]; counts = together == '8'
        print(f"LANE {together} at a time, {server}, {'which decides' if counts else 'diagnostic'}: {len(reads)} measured reads in {len({r['turn'] for r in reads})} passes"); before = len(broken)
        for route in sorted({rows[n]['route'] for n in real}):
            held = [r for r in reads if r['n'] in real and rows[r['n']]['route'] == route]; ms = [r['ms'] if r['status'] == 200 else max(10_000, r['ms']) for r in held]
            want = 3 * sum(rows[n]['route'] == route for n in real)
            if len(held) != want: broken.append(f'{route}: {len(held)} reads'); print(f'FAIL {route}: {len(held)} reads of {want}'); continue
            print(f'  {route}: {len(ms)} reads, median {at(ms, .5)}, slowest {max(ms)}'); rule(f'{route} p95', at(ms, .95), 1000); rule(f'{route} p99', at(ms, .99), 2500); rule(f'{route} failed', sum(r['status'] != 200 for r in held), 0, 'reads')
            for r in sorted(held, key=lambda r: -r['ms']):
                if r['ms'] > 2500: print(f"  OVER 2.5 s: row {r['n']}, pass {r['turn']}: {r['ms']} ms, status {r['status']}")
        extra = [r for r in reads if r['n'] not in real]
        if extra: print(f"  SUPPLEMENTARY, not judged: " + '; '.join(f"row {n} {[r['ms'] for r in extra if r['n'] == n]} ms, status {sorted({str(r['status']) for r in extra if r['n'] == n})}" for n in sorted({r['n'] for r in extra})))
        bad = [l.strip() for l in open(text) if l.startswith('BAD') or ' BAD ' in l]
        if not bad or any('no failed and no degraded' not in l for l in bad): broken.append('degraded or failed answers'); print('FAIL', bad or 'the report names no degraded count')
        if not counts: del broken[before:]
else:
    rows = list(csv.DictReader(open(sys.argv[2]), delimiter='\t')); server, LIST, MOST = sys.argv[4], '/api/v1/issues', 77_496
    REPAIRED = {LIST, '/api/v1/issues/{key}/comments', '/api/v1/agents/{session_id}/answers', '/api/v1/asks/open', '/api/v1/artifacts/{id}/text', '/api/v1/asks/{id}', '/api/v2/me/inbox'}
    EXEMPT = {'/api/v1/projects/{key}/artifacts'}
    lost = lambda s: str(s) in ('499', 'closed') or str(s)[:1] == '5'
    if sys.argv[3] == 'none': judged = [(r['route'], float(r['elapsed_ms']), r['status'], r) for r in rows]
    else:
        typical, worst, left = {}, {}, []
        for c in map(json.loads, open(sys.argv[3])):
            if c['server'] != server: continue
            kind = LIST if c['kind'] == 'list' else (c['route'], c['shape']); one = (max(c['ms']), next((s for s in c['status'] if s != '200'), '200'), c['shape'], c['size'], c['at'])
            if one[1] != '200' and lost(one[1]): one = (max(one[0], 10_000), *one[1:])
            if c['kind'] == 'list' and c['bytes'] > MOST and c['gzip_bytes'] > MOST: left.append((one, c['bytes'], c['gzip_bytes'])); continue
            if c['size'] == 'typical': typical[kind] = max(typical.get(kind, one), one)
            worst[kind] = max(worst.get(kind, one), one)
        for one, plain, packed in sorted(left, reverse=True): print(f'LEFT OUT list {one[2]}, {one[4]} back: {one[0]} ms, status {one[1]}, {plain} bytes, {packed} with gzip')
        judged, moved = [], collections.Counter()
        for r in rows:
            route, ms, status = r['route'], float(r['elapsed_ms']), r['status']; kind = LIST if route == LIST else (route, r['read_shape']); t, w = typical.get(kind), worst.get(kind)
            if t is None: judged.append((route, 10_000, 'closed', r)); moved[(route, r['read_shape'], 'NO FIXTURE')] += 1; continue
            fine = t[0] <= 300 and not lost(t[1]) and t[1] == '200'
            if ms <= 300 and not lost(status): new = (ms, status, 'its own') if fine else (t[0], t[1], f'typical: {t[2]}, {t[3]}, {t[4]}')
            elif route in REPAIRED: new = (w[0], w[1], f'worst: {w[2]}, {w[3]}, {w[4]}')
            elif fine: new = (ms, status, 'its own, slow')
            else: new = (max(ms, t[0]), status if lost(status) else t[1], f'the slower of its own and typical: {t[2]}, {t[4]}')
            judged.append((route, new[0], new[1], r)); moved[(route, r['read_shape'], f'{new[2]}' + ('' if new[2].startswith('its own') else f' = {new[0]:.0f} ms, status {new[1]}'))] += 1
        for (route, shape, what), n in sorted(moved.items()): print(f'  {n} reads of {route} | {shape}: {what}')
        if any(k[2] == 'NO FIXTURE' for k in moved): broken.append('a shape without a fixture'); print('FAIL a shape without a fixture')
    rule('reads together over 300 ms', sum(j[1] > 300 for j in judged), 605, f'of {len(judged):,} reads'); print(f'  p95 of all together: {at([j[1] for j in judged], .95):.0f} ms')
    for route in sorted({j[0] for j in judged}):
        held = [j for j in judged if j[0] == route]; bad = sum(lost(j[2]) for j in held)
        if route in EXEMPT: print(f'EXEMPT {route}: {len(held)} reads'); continue
        rule(f'{route} p99 of {len(held)}', at([j[1] for j in held], .99), 1000); rule(f'{route} failed of {len(held)}', bad, len(held) // 1000, 'reads')
print('VERDICT', 'pass' if not broken else f'fail: {broken}'); sys.exit(1 if broken else 0)
