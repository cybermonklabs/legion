"""verdict.py: R6 on the measured workload, by the rules of c-past-reads-finish, Verification v42.
search <replay.json> <count.jsonl> <server> <together>:<time.jsonl>:<report.txt> ...: the lanes of one head
reads <past-time-reads.tsv> <matrix.jsonl or none> <server> <full commit of the judged head>: production's 12,107 reads, each with its own time or a measured one"""
from twice import counted_twice
import collections, csv, json, math, os, sys
at = lambda held, share: sorted(held)[max(0, math.ceil(len(held) * share) - 1)]
broken = []
def rule(name, held, limit, unit='ms'):
    ok = held <= limit; print(f"{'PASS' if ok else 'FAIL'} {name}: {held:,.0f} {unit}, at most {limit:,.0f}"); ok or broken.append(name); return ok
if sys.argv[1] == 'search':
    rows = {r['n']: r for r in json.load(open(sys.argv[2]))}; real = {n for n in rows if int(n) <= 1000}; server = sys.argv[4]
    count = {r['n']: r for r in map(json.loads, open(sys.argv[3]))}; short, labelled = [], {}
    for n in sorted(real, key=int):
        c = count.get(n)
        if c is not None and counted_twice(c): labelled[n] = f"{c['total']} of {c['matching']}"; print(f"LABEL row {n}: {labelled[n]} texts, short only because a text that its words find is also found by its meaning; words {c['total_by_words']} of {c['by_words']}, by meaning {c['found_by_meaning']}. It is a row below its load all the same")
        if c is None or c['status'] != 200 or (c['total_by_words'] or 0) < c['by_words'] or c['words_known'] and not c['by_words'] and c['total_by_words'] or c['union_known'] and (c['total'] or 0) < c['matching']:
            short.append(n); print(f"SHORT row {n}: " + ('not counted' if c is None else f"status {c['status']}, words {c['total_by_words']} of {c['by_words']}, union {c['total']} of {c['matching']}{'' if c['union_known'] else ' (not held to)'}"))
    rule('rows below their load', len(short), 0, 'rows'); print(f'ROWS {len(real)} of production, {len(rows) - len(real)} supplementary')
    lanes = {int(a.split(':')[0]): a.split(':')[1] for a in sys.argv[5:]}; missed = {}
    for together, path in sorted(lanes.items(), reverse=True):
        reads = [r for r in map(json.loads, open(path)) if r['server'] == server and r['turn']]; before = len(broken)
        print(f"LANE {together} at a time, {server}: {len(reads)} measured reads in {len({r['turn'] for r in reads})} passes")
        for route in sorted({rows[n]['route'] for n in real}):
            held = [r for r in reads if r['n'] in real and rows[r['n']]['route'] == route]; ms = [r['ms'] if r['status'] == 200 else max(10_000, r['ms']) for r in held]
            want = 3 * sum(rows[n]['route'] == route for n in real)
            once = len({(r['n'], r['turn']) for r in held})
            if len(held) != want or once != want: broken.append(f'{route}: {len(held)} reads'); print(f'FAIL {route}: {len(held)} reads of {want}, {once} of them of another row or pass'); continue
            print(f'  {route}: {len(ms)} reads, median {at(ms, .5)}, slowest {max(ms)}'); rule(f'{route} p95', at(ms, .95), 1000); rule(f'{route} p99', at(ms, .99), 2500); rule(f'{route} failed', sum(r['status'] != 200 for r in held), 0, 'reads'); rule(f'{route} degraded', sum(r['degraded'] for r in held), 0, 'reads')
            for n in [n for n in labelled if rows[n]['route'] == route]:
                own, rest = [r['ms'] for r in held if r['n'] == n], [m for m, r in zip(ms, held) if r['n'] != n]; print(f'  LABELLED TIMES row {n}, {labelled[n]} texts: {own} ms; without it p95 {at(rest, .95)}, p99 {at(rest, .99)} ms' if rest else f'  LABELLED TIMES row {n}, {labelled[n]} texts: {own} ms')
            for r in sorted(held, key=lambda r: -r['ms']):
                if r['ms'] > 2500: print(f"  OVER 2.5 s: row {r['n']}, pass {r['turn']}: {r['ms']} ms, status {r['status']}")
        extra = [r for r in reads if r['n'] not in real]; print('  SUPPLEMENTARY, in no percentile: ' + '; '.join(f"row {n} {[r['ms'] for r in extra if r['n'] == n]} ms, status {sorted({str(r['status']) for r in extra if r['n'] == n})}" for n in sorted({r['n'] for r in extra})))
        once = len({(r['n'], r['turn']) for r in extra})
        if not len(extra) == once == 3 * (len(rows) - len(real)): broken.append('a supplementary row is not read in every pass'); print(f'FAIL supplementary rows: {once} reads of {3 * (len(rows) - len(real))}')
        rule('supplementary searches failed or degraded', sum(r['status'] != 200 or r['degraded'] for r in extra), 0, 'reads'); missed[together] = broken[before:]; del broken[before:]
    decides = 8 if 8 in missed and not missed[8] else 5 if 5 in missed else 8
    if decides not in missed: broken.append('the lane of 8 is not measured')
    else: broken += missed[decides]
    if missed.get(8): print(f"HEADROOM the lane of 8 misses {missed[8]}" + ('' if 5 in missed else ': the lane of 5 is to be run'))
    print(f'DECIDES the lane of {decides}')
else:
    rows = list(csv.DictReader(open(sys.argv[2]), delimiter='\t')); server, LIST, MOST = sys.argv[4], '/api/v1/issues', 77_496
    REPAIRED = {LIST, '/api/v1/issues/{key}/comments', '/api/v1/agents/{session_id}/answers', '/api/v1/asks/open', '/api/v1/artifacts/{id}/text', '/api/v1/asks/{id}', '/api/v2/me/inbox'}
    EXEMPT = {'/api/v1/projects/{key}/artifacts'}
    lost = lambda s: str(s) in ('499', 'closed') or str(s)[:1] == '5'
    if len(rows) != 12_107: broken.append(f'production has 12,107 reads, not {len(rows)}'); print(f'FAIL {len(rows)} reads of production, not 12,107')
    if sys.argv[3] == 'none': judged = [(r['route'], float(r['elapsed_ms']), r['status'], r) for r in rows]
    else:
        typical, worst, left, lists, sides, main_lists = {}, {}, [], {}, collections.defaultdict(dict), {}
        cases = [json.loads(l) for l in open(sys.argv[3])]; about, end = [c for c in cases if c['kind'] == 'about'], [c for c in cases if c['kind'] == 'end']; cases = [c for c in cases if c['kind'] in ('route', 'list')]; print('MEASURED', about)
        if len(about) != 1 or len(sys.argv) < 6 or about[0].get('head') != sys.argv[5]: broken.append('the file is not of the judged head'); print('FAIL the file does not name the judged head, once')
        if len(end) != 1 or end[0]['rows'] != len(cases): broken.append('the file is not whole'); print(f'FAIL the file is not whole: {len(cases)} cases, its end says {[e["rows"] for e in end]}')
        need = [tuple(l.rstrip('\n').split('\t')) for l in open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'CASES'))]; have = {(c['route'], c['shape'], c['size'], c['at']) for c in cases if c['server'] == server}; none = [n for n in need if n not in have]
        for n in none: print('FAIL NONE ' + ' | '.join(n) + ' back: the matrix has no such case')
        if none or len(need) < 272: broken.append(f'{len(none)} of {len(need)} cases of the matrix are missing')
        else: print(f'CASES each of the {len(need)} cases is measured, and {len(have - set(need))} more')
        for c in cases:
            odd = [s for s in c['status'] if s != '200' and not lost(s)]
            if odd: broken.append(f"{c['route']} {c['size']} is no read on {c['server']}"); print(f"FAIL {c['route']} | {c['shape']} | {c['size']}, {c['at']} back: {c['server']} answers {odd}, which is no read")
        for c in cases:
            if c['kind'] == 'route' and c['size'] != 'typical': sides[(c['route'], c['shape'], c['size'], c['at'])][c['server']] = (max(c['ms']), next((s for s in c['status'] if s != '200'), '200'))
            if c['kind'] == 'list' and c['server'] == 'main': main_lists[(c['shape'], c['at'])] = (max(c['ms']), next((s for s in c['status'] if s != '200'), '200'))
            if c['server'] != server: continue
            kind = LIST if c['kind'] == 'list' else (c['route'], c['shape']); one = (max(c['ms']), next((s for s in c['status'] if s != '200'), '200'), c['shape'], c['size'], c['at'])
            if one[1] != '200' and lost(one[1]): one = (max(one[0], 10_000), *one[1:])
            if c['kind'] == 'list' and c['bytes'] > MOST and c['gzip_bytes'] > MOST: left.append((one, c['bytes'], c['gzip_bytes'])); continue
            if c['kind'] == 'list': lists[one[2]] = max(lists.get(one[2], one), one)
            if c['size'] == 'typical': typical[kind] = max(typical.get(kind, one), one)
            worst[kind] = max(worst.get(kind, one), one)
        for one, plain, packed in sorted(left, reverse=True):
            other = main_lists.get((one[2], one[4])); slow = lambda o: o[0] > 1000 or lost(o[1]) or o[1] != '200'
            if other is None: broken.append(f'the largest list {one[2]}, {one[4]} back, is undecided'); print(f'FAIL UNDECIDED largest list {one[2]}, {one[4]} back: main did not read it')
            elif slow(one) and not slow(other): broken.append(f'the largest list {one[2]}, {one[4]} back, passes 1 s'); print(f'FAIL largest list {one[2]}, {one[4]} back: {one[0]} ms, status {one[1]}; on main {other[0]} ms')
            elif slow(one): print(f'REPORT largest list {one[2]}, {one[4]} back: {one[0]} ms, status {one[1]}; on main {other[0]} ms, status {other[1]}; no gate')
            print(f'LEFT OUT list {one[2]}, {one[4]} back: {one[0]} ms, status {one[1]}, {plain} bytes, {packed} with gzip')
        judged, moved, counted = [], collections.Counter(), []
        times = sorted(o[0] for o in lists.values()); middle = (times[(len(times) - 1) // 2] + times[len(times) // 2]) / 2 if times else None
        if times: print(f"LISTS {len(times)} kept cases, each at its slowest read and past time: the median {middle:.0f} ms (of an even number, the mean of the middle two), the slowest {max(lists.values())[2]}, {max(lists.values())[4]} back, {times[-1]} ms; " + ', '.join(f'{o[2]} {o[0]}' for o in sorted(lists.values())))
        logged = lambda route: at([float(r['elapsed_ms']) for r in rows if r['route'] == route], .99)
        for (route, shape, size, back), held in sorted(sides.items()):
            if route in REPAIRED: continue
            one, main = held.get(server), held.get('main')
            if one is None or main is None: broken.append(f'{route} {size} is not read on both'); print(f'FAIL {route} | {shape} | {size}, {back} back: {held}'); continue
            if lost(one[1]) or one[1] != '200': broken.append(f'{route} {size} fails'); print(f'FAIL largest fixture {route} | {shape} | {size}, {back} back: status {one[1]}')
            elif one[0] > 1000 and main[0] < 1000: broken.append(f'{route} {size} passes 1 s'); print(f'FAIL largest fixture {route} | {shape} | {size}, {back} back: {one[0]} ms, on main {main[0]} ms')
            elif one[0] > 1000: print(f'REPORT largest fixture {route} | {shape} | {size}, {back} back: {one[0]} ms, on main {main[0]} ms; the logged p99 of the route is {logged(route):.0f} ms')
        for r in rows:
            route, ms, status = r['route'], float(r['elapsed_ms']), r['status']; kind = LIST if route == LIST else (route, r['read_shape']); t, w = typical.get(kind), worst.get(kind)
            if t is None: counted.append(10_000); judged.append((route, 10_000, 'closed', r)); moved[(route, r['read_shape'], 'NO FIXTURE')] += 1; continue
            fine = t[0] <= 300 and not lost(t[1]) and t[1] == '200'
            if ms <= 300 and not lost(status): new = (ms, status, 'its own') if fine else (t[0], t[1], f'typical: {t[2]}, {t[3]}, {t[4]}')
            elif route in REPAIRED: new = (w[0], w[1], f'worst: {w[2]}, {w[3]}, {w[4]}')
            elif fine: new = (ms, status, 'its own, slow')
            else: new = (max(ms, t[0]), status if lost(status) else t[1], f'the slower of its own and typical: {t[2]}, {t[4]}')
            counted.append(middle if route == LIST and new[2].startswith('worst') and middle is not None else new[0]); judged.append((route, new[0], new[1], r)); moved[(route, r['read_shape'], f'{new[2]}' + ('' if new[2].startswith('its own') else f' = {new[0]:.0f} ms, status {new[1]}'))] += 1
        for (route, shape, what), n in sorted(moved.items()): print(f'  {n} reads of {route} | {shape}: {what}')
        if any(k[2] == 'NO FIXTURE' for k in moved): broken.append('a shape without a fixture'); print('FAIL a shape without a fixture')
    if sys.argv[3] == 'none': counted = [j[1] for j in judged]
    rule('reads together over 300 ms', sum(ms > 300 for ms in counted), 605, f'of {len(counted):,} reads'); print(f'  p95 of all together: {at(counted, .95):.0f} ms; with the slowest list case in place of the median one {sum(j[1] > 300 for j in judged)} reads over 300 ms')
    for route in sorted({j[0] for j in judged}):
        held = [j for j in judged if j[0] == route]; bad = sum(lost(j[2]) for j in held)
        if route in EXEMPT: print(f'EXEMPT {route}: {len(held)} reads'); continue
        rule(f'{route} p99 of {len(held)}', at([j[1] for j in held], .99), 1000); rule(f'{route} failed of {len(held)}', bad, len(held) // 1000, 'reads')
print('VERDICT', 'pass' if not broken else f'fail: {broken}'); sys.exit(1 if broken else 0)
