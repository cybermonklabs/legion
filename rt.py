"""rt.py: the stages of the Job that looks for causes of slow searches. It gives no verdict of R6.
told <replay.json> <lane.jsonl>: a lane's times by route and by kind of search, with every row, without row 35, and without rows 24 and 35
clock <replay.json> <schedule.tsv> <out.jsonl> <name=port+port>: the captured searches at their recorded starts, with every overlap and idle gaps cut
alike <replay.json> <out.jsonl> <stored answers of the exact build> <name=port> <name=port>: both answers to each captured search, whole
pairs <turns3's jsonl> <first> <second>: the searches of real words that the two answer otherwise
plans <replay.json> <out.jsonl> <port> <rows>: the plan of each statement of a row, in words
tries <replay.json> <out.jsonl> <port> <file.try.py>: another form of a statement against the server's own, by turns"""
import collections, concurrent.futures, hashlib, json, math, os, re, sys, time, urllib.parse as u, urllib.request as r
at = lambda held, share: sorted(held)[max(0, math.ceil(len(held) * share) - 1)] if held else None
real = lambda row: int(row['n']) <= 1000
KINDS = [('all kinds, one project', lambda r: r['mode'] == 'meaning' and r['project'] != 'none' and r['kinds'] == 'all'), ('all kinds, every project', lambda r: r['mode'] == 'meaning' and r['project'] == 'none' and r['kinds'] == 'all'),
         ('asks alone, one project', lambda r: r['mode'] == 'meaning' and r['kinds'] == 'ask' and r['project'] != 'none'), ('asks alone, every project', lambda r: r['mode'] == 'meaning' and r['kinds'] == 'ask' and r['project'] == 'none'), ('issues alone', lambda r: r['mode'] == 'meaning' and r['kinds'] == 'issue'),
         ('several kinds', lambda r: r['mode'] == 'meaning' and ',' in r['kinds']), ('by words, comments alone', lambda r: r['mode'] != 'meaning' and r['kinds'] == 'comment'), ('by words, documents alone', lambda r: r['mode'] != 'meaning' and r['kinds'] == 'document'), ('by words, issues alone', lambda r: r['mode'] != 'meaning' and r['kinds'] == 'issue')]
def get(port, path, headers={}, wait=900, body=None):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', data=None if body is None else json.dumps(body).encode(), headers=headers), timeout=wait) as a: return a.status, a.read().decode(), a.headers
    except r.HTTPError as e: return e.code, e.read().decode(), e.headers
    except TimeoutError: return 'closed', '', {}
    except OSError as e: return ('closed' if isinstance(getattr(e, 'reason', None), TimeoutError) else 'gone'), '', {}
def search(port, row, embed=None, wait=900):
    status, body, head = get(port, row['target'] + '&' + u.urlencode({'as_of': row['as_of']}), {'Z-Embed': str(row['embedding_ms'] if embed is None else embed)} if row['mode'] == 'meaning' and 'keywords_only' not in row['target'] else {}, wait)
    ms = head.get('Z-Elapsed'); return dict(ms=10_000 if ms is None else round(float(ms)), status=status, degraded='"degraded"' in body, statements=head.get('Z-Statements'), body=body)
plain = lambda body: re.sub(r'"took_ms":[0-9]+,?|"search_id":"[^"]*",?', '', body)
def spent(text): return {k: float(v.split('/')[0]) for k, v in (part.split('=') for part in (text or '').split())}
def told(rows, reads):
    """Percentiles as verdict.py takes them: a search that failed counts as 10 s at least."""
    took = lambda x: x['ms'] if x['status'] == 200 else max(10_000, x['ms']); bad = 0
    for server in dict.fromkeys(x['server'] for x in reads):
        held = [x for x in reads if x['server'] == server and x['turn'] and real(rows[x['n']])]; turns = sorted({x['turn'] for x in held})
        for route in sorted({rows[x['n']]['route'] for x in held}):
            for what, out in (('every row', ()), ('information: without row 35', ('35',)), ('information: without rows 24 and 35', ('24', '35'))):
                some = [x for x in held if rows[x['n']]['route'] == route and x['n'] not in out]; ms = [took(x) for x in some]
                if out and len(some) == sum(rows[x['n']]['route'] == route for x in held): continue
                print(f"TOLD {server} {route}, {what}: {len(some)} reads in {len(turns)} passes, {sum(x['status'] != 200 for x in some)} failed, {sum(x['degraded'] for x in some)} degraded, median {at(ms, .5)}, p95 {at(ms, .95)} (limit 1000), p99 {at(ms, .99)} (limit 2500), slowest {max(ms)} ms, over 1 s {sum(m > 1000 for m in ms)}, over 2.5 s {sum(m > 2500 for m in ms)}")
        for kind, test in KINDS:
            some = [x for x in held if test(rows[x['n']])]; ms = [took(x) for x in some]; own = [took(x) - rows[x['n']]['embedding_ms'] for x in some]
            if ms: print(f"KIND {server} | {kind}, {len({x['n'] for x in some})} rows | median {at(ms, .5)}, p95 {at(ms, .95)}, slowest {max(ms)} ms | less the embedding median {at(own, .5)}, p95 {at(own, .95)}")
        by = collections.defaultdict(list)
        for x in held: by[x['n']].append(took(x))
        for route in sorted({rows[n]['route'] for n in by}):
            own = [n for n in by if rows[n]['route'] == route]; print(f"OVER 1 s {server} {route}: {sum(at(by[n], .5) > 1000 for n in own)} of {len(own)} searches by their median, in each pass {[sum(took(x) > 1000 for x in held if x['turn'] == t and rows[x['n']]['route'] == route) for t in turns]}")
        parts = collections.defaultdict(lambda: collections.defaultdict(list))
        for x in held:
            for k, v in spent(x.get('statements')).items(): parts[x['n']][k].append(v)
        if parts:
            for kind, test in KINDS:
                some = [n for n in parts if test(rows[n])]
                if some: print(f"STATEMENTS {server} | {kind}, {len(some)} rows, median and p95 of the rows in ms: " + ', '.join(f"{k} {at(v, .5):.0f}/{at(v, .95):.0f}" for k in ('docwords', 'restwords', 'words', 'page', 'alone', 'other') if (v := [at(parts[n][k], .5) for n in some if parts[n].get(k)])))
            for n in sorted(parts, key=lambda n: -at(by[n], .5))[:60]: print(f"STATEMENTS {server} row {n}, {rows[n]['mode']} {rows[n]['project']} {rows[n]['kinds']}: whole {at(by[n], .5)} ms, embedding {rows[n]['embedding_ms']}, " + ', '.join(f'{k} {at(v, .5):.0f}' for k, v in parts[n].items()))
        slow = sorted(by, key=lambda n: -at(by[n], .5)); print(f'SLOW {server}, rows over 1 s by their median, {sum(at(v, .5) > 1000 for v in by.values())} of {len(by)}: ' + ', '.join(f"{n} {at(by[n], .5)}" for n in slow if at(by[n], .5) > 1000))
        kept = collections.defaultdict(set); every = [x for x in reads if x['server'] == server and x.get('sha')]
        for x in every:
            if x['status'] == 200 and not x['degraded']: kept[x['n']].add(x['sha'])
        moved = sorted((n for n, v in kept.items() if len(v) > 1), key=int); print(f"STEADY {server}: {len(kept) - len(moved)} of {len(kept)} rows gave one answer in every pass that answered whole, the uncounted one too; others: {[(n, len(kept[n])) for n in moved] or 'none'}")
        for n in moved: print(f"UNSTEADY {server} row {n}, {rows[n]['mode']} {rows[n]['project']} {rows[n]['kinds']}: " + ', '.join(f"pass {x['turn']} {x['sha']} total {x.get('total')} {x['ms']} ms" for x in every if x['n'] == n))
        lost = [(x['n'], x['turn'], x['status'], x['ms']) for x in held if x['status'] != 200]; print(f'FAILED {server}: {lost or "none"}'); short = {t: sum(x['turn'] == t for x in held) for t in turns}
        if len(set(short.values())) != 1 or min(short.values(), default=0) != sum(real(row) for row in rows.values()): bad = 1; print(f'PROVES NOTHING: {server} was not asked every row in every pass: {short}')
    names = list(dict.fromkeys(x['server'] for x in reads))
    if len(names) == 2:
        each = collections.defaultdict(lambda: collections.defaultdict(list))
        for x in reads:
            if x['turn'] and real(rows[x['n']]): each[x['n']][x['server']].append(took(x))
        a, b = names; pairs = sorted(((n, at(v[a], .5), at(v[b], .5)) for n, v in each.items() if v[a] and v[b]), key=lambda p: -max(p[1:]))
        for n, x, y in pairs:
            if max(x, y) > 1000: print(f"BESIDE row {n}, {rows[n]['mode']} {rows[n]['project']} {rows[n]['kinds']}: {a} {x} ms, {b} {y} ms by their medians, embedding {rows[n]['embedding_ms']} | {a} {each[n][a]}, {b} {each[n][b]}")
        print(f"BESIDE {b} is faster by over 10 in 100 in {sum(y < .9 * x for _, x, y in pairs)} of {len(pairs)} rows, slower by over 10 in 100 in {sum(y > 1.1 * x for _, x, y in pairs)}; slower by over 100 ms: {[(n, x, y) for n, x, y in pairs if y > x + 100] or 'none'}")
    return bad
def nodes(plan):
    yield plan
    for one in plan.get('Plans', []): yield from nodes(one)
def own_time(n, ctes={}):
    """What a node took without its children, and a scan of a CTE without the CTE's own plan, which stands beside it as an InitPlan."""
    whole = lambda x: x.get('Actual Total Time', 0) * x.get('Actual Loops', 1); below = sum(whole(c) for c in n.get('Plans', []) if c.get('Parent Relationship') != 'InitPlan')
    if n['Node Type'].startswith('Gather'): below /= 1 + n.get('Workers Launched', 0)
    return max(0, whole(n) - below - (whole(ctes[n['CTE Name']]) if n.get('CTE Name') in ctes else 0))
def named(n):
    what = [n['Node Type'], n.get('Relation Name'), n.get('Index Name'), n.get('CTE Name') and 'cte ' + n['CTE Name'], n.get('Function Name') and 'fn ' + n['Function Name'], n.get('Subplan Name') and '[' + n['Subplan Name'] + ']']
    more = [f"{k} {n[f]:,}" for f, k in (('Rows Removed by Index Recheck', 'recheck drops'), ('Rows Removed by Filter', 'filter drops'), ('Rows Removed by Join Filter', 'join drops'), ('Lossy Heap Blocks', 'LOSSY blocks'), ('Exact Heap Blocks', 'exact blocks'), ('Temp Written Blocks', 'temp written')) if n.get(f)]
    return ' '.join(w for w in what if w) + f" | rows {n.get('Actual Rows', 0):,.0f} x {n.get('Actual Loops', 0):,}, planned {n.get('Plan Rows', 0):,}" + (' | ' + ', '.join(more) if more else '')
def explained(tag, text):
    plan = json.loads(text) if isinstance(text, str) else text; top = plan[0]['Plan']; every = list(nodes(top))
    print(f"PLAN {tag}: {plan[0]['Execution Time']:.0f} ms, planning {plan[0]['Planning Time']:.0f} | blocks hit {top.get('Shared Hit Blocks', 0):,}, read {top.get('Shared Read Blocks', 0):,}, temporary {top.get('Temp Written Blocks', 0):,} | lossy blocks {sum(n.get('Lossy Heap Blocks', 0) for n in every):,}, dropped by a recheck {sum(n.get('Rows Removed by Index Recheck', 0) * n.get('Actual Loops', 1) for n in every):,}, by a filter {sum(n.get('Rows Removed by Filter', 0) * n.get('Actual Loops', 1) for n in every):,}")
    ctes = {n['Subplan Name'][4:]: n for n in every if n.get('Subplan Name', '').startswith('CTE ')}
    for n in sorted(every, key=lambda n: own_time(n, ctes), reverse=True)[:7]: print(f"PLAN   {tag} own {own_time(n, ctes):.0f} ms, blocks {n.get('Shared Hit Blocks', 0) + n.get('Shared Read Blocks', 0):,} | {named(n)}")
if __name__ == '__main__':
    mode = sys.argv[1]; load = lambda path: {x['n']: x for x in json.load(open(path))}
    if mode == 'told': sys.exit(told(load(sys.argv[2]), list(map(json.loads, open(sys.argv[3])))))
    if mode == 'clock':
        rows, plan, out = load(sys.argv[2]), [(l.split('\t')[0], int(l.split('\t')[1])) for l in open(sys.argv[3]) if l[0].isdigit()], open(sys.argv[4], 'w'); name, ports = sys.argv[5].split('='); ports = ports.split('+'); passes = int(os.environ.get('PASSES', 3)); reads = []
        if sorted(n for n, _ in plan) != sorted(n for n, x in rows.items() if real(x)): sys.exit('PROVES NOTHING: the recorded times are not those of the captured searches')
        with concurrent.futures.ThreadPoolExecutor(8) as pool: list(pool.map(lambda n: search(ports[0], rows[n], wait=10), [n for n, _ in plan]))
        print(f'CLOCK {len(plan)} searches in {plan[-1][1] / 1000:.0f} s a pass, one uncounted pass before, {passes} counted', flush=True)
        for turn in range(1, passes + 1):
            began, lock, late, open_, most, span = time.monotonic() + 1, __import__('threading').Lock(), [], 0, 0, collections.Counter()
            def one(i, n, due):
                global open_, most
                late.append((time.monotonic() - began) * 1000 - due)
                with lock: open_ += 1; most = max(most, open_); span[open_] += 1
                got = search(ports[i % len(ports)], rows[n], wait=10); body = got.pop('body')
                with lock: open_ -= 1
                return dict(server=name, turn=turn, n=n, due=due, sha=hashlib.sha256(plain(body).encode()).hexdigest()[:16], **got)
            with concurrent.futures.ThreadPoolExecutor(64) as pool:
                asked = []
                for i, (n, due) in enumerate(plan): time.sleep(max(0, began + due / 1000 - time.monotonic())); asked.append(pool.submit(one, i, n, due))
                held = [a.result() for a in asked]
            for x in held: out.write(json.dumps(x) + '\n')
            out.flush(); reads += held; print(f'CLOCK pass {turn}: {len(held)} searches, at most {most} at once, searches that began as the first, second ... of those open {dict(sorted(span.items()))}, sent at most {max(late):.0f} ms late', flush=True)
            if max(late) > 250: print(f'PROVES NOTHING: a search of pass {turn} was sent {max(late):.0f} ms late'); sys.exit(1)
        sys.exit(told({n: x for n, x in rows.items() if real(x)}, reads))
    if mode == 'alike':
        rows, out, stored = load(sys.argv[2]), open(sys.argv[3], 'w'), {x['n']: x['sha'] for x in map(json.loads, open(sys.argv[4]))}; (a, pa), (b, pb) = (x.split('=') for x in sys.argv[5:7]); unlike, off, broke = [], collections.defaultdict(list), []
        def both(row): return row, search(pa, row, 0), search(pb, row, 0)
        with concurrent.futures.ThreadPoolExecutor(4) as pool: held = list(pool.map(both, rows.values()))
        hits = lambda x: [(h['kind'], h['id']) for h in json.loads(x['body']).get('results') or []] if x['status'] == 200 else None
        for row, x, y in held:
            n = row['n']
            for name, one in ((a, x), (b, y)):
                if one['status'] != 200 or one['degraded']: broke.append((name, n, one['status'], one['ms'], one['degraded']))
                if hashlib.sha256(plain(one['body']).encode()).hexdigest()[:16] != stored.get(n): off[name].append(n)
            if plain(x['body']) == plain(y['body']) and x['status'] == y['status']: continue
            unlike.append(n); out.write(json.dumps(dict(n=n, mode=row['mode'], kinds=row['kinds'], project=row['project'], **{a: x['body'], b: y['body']})) + '\n'); hx, hy = hits(x), hits(y)
            total = lambda one: json.loads(one['body']).get('total') if one['status'] == 200 else None
            print(f"UNLIKE row {n}, {row['mode']} {row['project']} {row['kinds']} | {a}: status {x['status']}, {x['ms']} ms, total {total(x)}, {len(hx or [])} hits, as the exact build {n not in off[a]} | {b}: status {y['status']}, {y['ms']} ms, total {total(y)}, {len(hy or [])} hits, as the exact build {n not in off[b]} | {a} alone {[h for h in hx or [] if h not in (hy or [])][:4]}, {b} alone {[h for h in hy or [] if h not in (hx or [])][:4]}{', the same hits' if hx is not None and hy is not None and sorted(hx) == sorted(hy) else ''}{', in the same order' if hx == hy else ''}")
        print(f"ALIKE {len(rows) - len(unlike)} of {len(rows)} captured searches have the same answer at {a} and {b}, byte for byte but for the time and the id; others: {unlike}"); print(f"ALIKE against the exact build at the reference: {a} {len(rows) - len(off[a])}, {b} {len(rows) - len(off[b])} of {len(rows)}; others: {a} {off[a]}, {b} {off[b]}")
        print(f"ALIKE of these answers {sum(bool(hits(x)) for _, x, _ in held)} hold at least one hit at {a}, {len({plain(x['body']) for _, x, _ in held})} are different from one another")
        if broke: print(f'PROVES NOTHING: answers that are no whole ones: {broke[:12]}')
        sys.exit(bool(broke))
    if mode == 'pairs':
        a, b, every, unlike = sys.argv[3], sys.argv[4], list(map(json.loads, open(sys.argv[2]))), []
        for x in every:
            if x['sha'][a] == x['sha'][b]: continue
            unlike.append(x); page = {n: [(h['kind'], h['id']) for h in json.loads(re.sub(r',\s*}', '}', x['answers'][n][2])).get('results') or []] for n in (a, b)}
            print(f"UNLIKE {x['shape']}, {x['at']}{', by words alone' if x['words'] else ''}, {x['query']!r} | {a} status {x['status'][a]}, {x['ms'][a]} ms, {b} status {x['status'][b]}, {x['ms'][b]} ms | {a} as the exact build {x['sha'][a] == x['sha'].get('exact')}, {b} {x['sha'][b] == x['sha'].get('exact')} | {a} alone {[h for h in page[a] if h not in page[b]][:4]}, {b} alone {[h for h in page[b] if h not in page[a]][:4]}, pages of {len(page[a])} and {len(page[b])}")
        broke = [(x['shape'], x['at'], x['status']) for x in every if any(s != 200 for s in x['status'].values()) or x['degraded']]
        for n in (a, b): print(f"ALIKE against the exact build: {n} {sum(x['sha'][n] == x['sha'].get('exact') for x in every)} of {len(every)} searches of real words")
        print(f'ALIKE {len(every) - len(unlike)} of {len(every)} searches of real words have the same answer at {a} and {b}'); broke and print(f'PROVES NOTHING: {len(broke)} answers are no whole ones: {broke[:5]}'); sys.exit(bool(broke) or len(every) != 368 and not os.environ.get('SMALL'))
    if mode == 'plans':
        rows, out, port, bad = load(sys.argv[2]), open(sys.argv[3], 'w'), sys.argv[4], 0
        for n in sys.argv[5].split(','):
            row = rows[n]; asked = [search(port, row, 0) for _ in range(3)]; took = [x['ms'] for x in asked]; status, text, _ = get(port, '/_explain')
            if status != 200 or not json.loads(text or '{}'): bad = 1; print(f'PROVES NOTHING: no plan of row {n}: {status} {text[:200]}'); continue
            get(port, '/_sent'); search(port, row, 0); sent = json.loads(get(port, '/_sent')[1]) or []; small = [x for x in sent if x['sql'] != 'the search']; print(f"SMALL row {n}: {len(sent)} statements, {sum(x['ms'] for x in small):.1f} ms in {len(small)} beside the main one")
            for i, x in enumerate(small, 1): print(f"SMALL   row {n} {i}: {x['ms']:.2f} ms | {' '.join(x['sql'].split())[:230]}")
            plans = json.loads(text); print(f"ROW {n} | {row['mode']} {row['project']} {row['kinds']}, {row['words']} words, {row['by_words']} matches by words | without its embedding {took} ms, its statements {[x['statements'] for x in asked]}", flush=True); out.write(json.dumps(dict(n=n, ms=took, plans=plans)) + '\n'); out.flush()
            status, text, _ = get(port, '/_role'); roles = json.loads(text) if status == 200 else {}
            if not roles: bad = 1; print(f'PROVES NOTHING: nobody knows as whom the plans of row {n} run: {status} {text[:200]}')
            print(f"ROLE row {n}: " + ', '.join(f"{k} as {x['role']}, row security on issues {'on' if x['row_security'] else 'off'}{', viewer open ' + str(x['open']) if x['row_security'] else ''}" for k, x in roles.items())); want = os.environ.get('AS')
            own = [str(x.get('Filter')) for plan in plans.values() for x in nodes(plan[0]['Plan']) if x.get('Relation Name') == 'issues']; under = sum(bool(re.search(r'project_key = \(?(hashed )?SubPlan \d+', f)) for f in own); print(f'POLICY row {n}: {under} of {len(own)} reads of issues in its plans are under the policy')
            if want and own and not under: bad = 1; print(f'PROVES NOTHING: no read of issues in the plans of row {n} is under the policy')
            if want and any(x['role'] != want or not x['row_security'] for x in roles.values()): bad = 1; print(f'PROVES NOTHING: the plans of row {n} do not run as {want} under row security')
            for name, plan in plans.items(): print(f"SETTINGS row {n} {name}: {plan[0].get('Settings')}"); explained(f'row {n} {name}', plan)
            if 'page' in plans:
                status, text, _ = get(port, '/_nested?name=page'); said = [x.split('plan:', 1) for x in json.loads(text) if 'plan:' in x] if status == 200 else []; inside = [dict(json.loads(x[1]), ms=float(x[0].split()[1])) for x in said]
                if len(inside) < 2: bad |= not inside; print(f"NESTED row {n}: {len(inside)} plans, {text[:200] if not inside else 'so nothing ran inside a function'}")
                for i, one in enumerate([x for x in sorted(inside, key=lambda x: -x['ms']) if '_candidates as' not in x.get('Query Text', '')][:6]): print(f"NESTED row {n}, statement {i + 1} inside: {' '.join(one.get('Query Text', '').split())[:160]}"); explained(f'row {n} inside {i + 1}', [{'Execution Time': one['ms'], 'Planning Time': 0, 'Plan': one['Plan']}])
                out.write(json.dumps(dict(n=n, nested=inside)) + '\n')
            if n in os.environ.get('MEMORY', '').split(','):
                for name in plans:
                    was, now = (json.loads(x[1]) if x[0] == 200 else print(f'PROVES NOTHING: {x[1][:200]}') for x in (get(port, '/_try', body=dict(Name=name, Times=3)), get(port, '/_try', body=dict(Name=name, Times=3, Plan=True, Settings=["set local work_mem = '64MB'"]))))
                    if not was or not now: bad = 1; continue
                    print(f"MEMORY row {n} {name}: {was['ms']} ms with the server's settings, {now['ms']} with work_mem 64 MB, rows {'the same' if was['sha'] == now['sha'] else 'NOT THE SAME'}"); explained(f'row {n} {name}, 64 MB', now['plan']); out.write(json.dumps(dict(n=n, memory=name, was=was, now=now)) + '\n')
        sys.exit(bad)
    if mode == 'slower':  # slower <rows.json> <lane.jsonl> <without> <with> <rows always in>: the rows whose plans are wanted, those that got slower first
        rows, a, b = load(sys.argv[2]), sys.argv[4], sys.argv[5]; ms = collections.defaultdict(lambda: collections.defaultdict(list))
        for x in map(json.loads, open(sys.argv[3])):
            if x['turn']: ms[x['n']][x['server']].append(x['ms'] if x['status'] == 200 else max(10_000, x['ms']))
        more = sorted(((at(v[b], .5) - at(v[a], .5), n) for n, v in ms.items() if v[a] and v[b] and at(v[b], .5) > max(1.1 * at(v[a], .5), at(v[a], .5) + 50)), reverse=True)
        print(','.join(dict.fromkeys([n for _, n in more][:30] + [n for n in sys.argv[6].split(',') if n in rows]))); print(f'SLOWER {len(more)} rows with {b} by over 10 in 100 and 50 ms: {[(n, round(d)) for d, n in more][:40]}', file=sys.stderr); sys.exit(0)
    if mode == 'agree':  # agree <a.jsonl> <b.jsonl>: two trials of one statement that both answer for another time than the search, held to each other
        a, b = ({(x['n'], x['which']): x['now'] for x in map(json.loads, open(p))} for p in sys.argv[2:4]); na, nb = (os.path.basename(p)[4:-len('.jsonl')] for p in sys.argv[2:4]); unlike = []
        for k in sorted(a.keys() | b.keys(), key=lambda k: (int(k[0]), k[1])):
            if k not in a or k not in b: unlike.append(k[0]); print(f"AGREE row {k[0]} {k[1]}: only {na if k in a else nb} has a result"); continue
            both = a[k] + b[k]; whole = len({x['sha'] for x in both}) == 1; same = whole or both[0]['rows'] == 1 and len({x.get('set') for x in both}) == 1; same or unlike.append(k[0]); ms = [at(sum((x['ms'] for x in half), []), .5) for half in (a[k], b[k])]
            print(f"AGREE row {k[0]} {k[1]}: {na} {ms[0]:.0f} ms, {nb} {ms[1]:.0f} ms | rows {'the same, byte for byte' if whole else 'the same members in another order' if same else 'NOT THE SAME'}")
        print(f"AGREE {na} and {nb}: {len(a.keys() | b.keys()) - len(unlike)} of {len(a.keys() | b.keys())} the same; others: {unlike or 'none'}"); sys.exit(0)
    if mode == 'tries':
        rows, out, port, path = load(sys.argv[2]), open(sys.argv[3], 'w'), sys.argv[4], sys.argv[5]; form = {}; exec(compile(open(path).read(), path, 'exec'), form); name = os.path.basename(path)[:-len('.try.py')]; bad = 0; chosen = form.get('ROWS') or '85,31,61,24,86,104'.split(',')
        for n in map(str, chosen):
            search(port, rows[n], 0); status, text, _ = get(port, '/_held'); held = json.loads(text)['statements'] if status == 200 else {}
            if not held: bad = 1; print(f'PROVES NOTHING: row {n} holds no statement'); continue
            for which, sql in held.items():
                settings = form.get('SETTINGS', [])
                try: new = form['change'](which, sql, rows[n]) if 'change' in form else sql
                except Exception as e: bad = 1; print(f'TRY {name} row {n} {which} REFUSED: its change ends in {type(e).__name__}: {str(e)[:300]}'); continue
                if new == sql and not settings: continue
                got = [get(port, '/_try', body=b) for b in (dict(Name=which, Times=2), dict(Name=which, SQL=new, Settings=settings, Times=2, Plan=True), dict(Name=which, Times=2), dict(Name=which, SQL=new, Settings=settings, Times=2))]; wrong = next((g for g in got if g[0] != 200), None)
                if wrong: bad = 1; print(f'TRY {name} row {n} {which} REFUSED: {wrong[1][:400]}'); continue
                a1, b1, a2, b2 = (json.loads(g[1]) for g in got); tried = (a1, b1, a2, b2); whole = len({x['sha'] for x in tried}) == 1; same = whole or b1['rows'] == 1 and len({x.get('set') for x in tried}) == 1; bad |= not same
                print(f"TRY {name} row {n} {which}: {at(a1['ms'] + a2['ms'], .5):.0f} ms now, {at(b1['ms'] + b2['ms'], .5):.0f} ms so ({', '.join(f'{m:.0f}' for m in b1['ms'] + b2['ms'])}) | rows {'the same, byte for byte' if whole else 'the same members in another order' if same else 'NOT THE SAME'}, {b1['rows']}", flush=True); explained(f'{name} row {n} {which}', b1['plan']); out.write(json.dumps(dict(n=n, which=which, was=[a1, a2], now=[b1, b2])) + '\n'); out.flush()
        print(f"TRY {name} ends{', with a row refused or not the same' if bad else ''}"); sys.exit(0)
    sys.exit(__doc__)
