"""replay.py count|time <replay.json> <out.jsonl> <name=port> ...: production's table of past-time searches, on database S."""
from twice import counted_twice
from limits import timed_out, why
import concurrent.futures, collections, hashlib, json, math, os, random, re, sys, time, urllib.parse as u, urllib.request as r
if sys.argv[1] == 'oracle':  # oracle <time.jsonl> <time.jsonl of the exact build>: every answer of the timed servers against the one of main made exact
    exact, shas, rc = {}, collections.defaultdict(lambda: collections.defaultdict(set)), 0
    for one in map(json.loads, open(sys.argv[3])): exact.setdefault(one['n'], set()).add((str(one['status']), one['sha']))
    for one in map(json.loads, open(sys.argv[2])): shas[one['server']][one['n']].add((str(one['status']) if not timed_out(one) else 'time', one['sha']))
    if not exact or any(len(v) != 1 or min(v)[0] != '200' for v in exact.values()): print('PROVES NOTHING: the oracle did not answer every row in one way', [n for n, v in exact.items() if len(v) != 1 or min(v)[0] != '200'][:20]); rc = 1
    for name, held in shas.items():
        unlike = [n for n in exact if held.get(n) != exact[n]]; print(f"ORACLE {name}: {len(exact) - len(unlike)} of {len(exact)} rows answer as main made exact, byte for byte, in every pass; others: {unlike}")
        cut = [n for n in unlike if held.get(n) and {a for a in held[n] if a[0] != 'time'} <= exact[n]] if os.environ.get('CUT') == 'time' else []; unlike = [n for n in unlike if n not in cut]
        if cut: print(f'CUT OFF {name}: {len(cut)} rows have a search that a limit of time ended, at the client or at the server, and no other answer than the oracle: {cut[:20]}')
        if unlike and name != 'main': print(f'PROVES NOTHING: {name} answers otherwise than the oracle in {len(unlike)} rows, row {unlike[0]} first'); rc = 1
    sys.exit(rc)
if sys.argv[1] == 'waited':  # waited <replay.json> <time.jsonl>: how long the server's embedder held each search by meaning, as it reports with the answer, against the delay of its row
    rows, of, short = {r['n']: r for r in json.load(open(sys.argv[2]))}, collections.defaultdict(list), []
    for read in map(json.loads, open(sys.argv[3])):
        row = rows[read['n']]
        if row['mode'] != 'meaning' or 'keywords_only' in row['target'] or read['status'] != 200 or read['degraded'] and read['why'] != 'meaning_timeout': continue
        of[read['server']].append(read)
        if read.get('embedded') is None or read['embedded'] < row['embedding_ms']: short.append(f"{read['server']} row {read['n']}, pass {read['turn']}: {read.get('embedded')} of {row['embedding_ms']} ms")
    for server, held in of.items():
        print(f"WAITED {server}: the embedder held {sum(read.get('embedded') is not None and read['embedded'] >= rows[read['n']]['embedding_ms'] for read in held)} of {len(held)} searches by meaning for at least the delay of its row")
        for n in ('25', '105'):
            some = [read for read in held if read['n'] == n]
            if some: print(f"WAITED {server} row {n}: its delay {rows[n]['embedding_ms']} ms, held for {[read.get('embedded') and round(read['embedded']) for read in some]} ms, the whole request {[read['ms'] for read in some]} ms, {sum(read['degraded'] for read in some)} of {len(some)} answers degraded")
    if short or not of: print(f'PROVES NOTHING: {len(short)} of {sum(map(len, of.values()))} searches by meaning were held for less than their delay, or the embedder reports nothing of them: {short[:3]}'); sys.exit(1)
    sys.exit(0)
if sys.argv[1] == 'steps':  # steps <replay.json> <time.jsonl> <records.tsv> <out.jsonl>: the record's steps of each row's searches
    rows = {r['n']: r for r in json.load(open(sys.argv[2]))}; held = {}
    for line in open(sys.argv[4]):
        id, shape, total_us, embed_us, steps = line.rstrip('\n').split('\t')
        held[id] = dict(shape=shape, total=int(total_us) / 1000, steps={s['name']: s['us'] / 1000 for s in json.loads(steps.replace('\\\\', '\\'))})
    of = collections.defaultdict(lambda: collections.defaultdict(list))
    for read in map(json.loads, open(sys.argv[3])):
        if not read['turn'] or read['search'] not in held: continue
        one = of[(read['server'], read['n'])]; one['server_ms'].append(read['ms'])
        for name, ms in held[read['search']]['steps'].items(): one[name].append(ms)
    with open(sys.argv[5], 'w') as out:
        for (server, n), one in of.items(): out.write(json.dumps(dict(server=server, n=n, matching=rows[n]['matching'], embedding_ms=rows[n]['embedding_ms'], reads=len(one['server_ms']), **{k: round(sorted(v)[len(v) // 2], 1) for k, v in one.items()})) + '\n')
    for server in sorted({s for s, _ in of}):
        some = [one for (s, n), one in of.items() if s == server and rows[n]['mode'] == 'meaning']; names = collections.Counter(k for one in some for k in one)
        mid = lambda v: sorted(v)[len(v) // 2]
        print(f'STEPS {server}, {len(some)} rows by meaning, median and p95 of the rows: ' + ', '.join(f"{k} {mid([mid(o[k]) for o in some if k in o]):.0f}/{sorted(mid(o[k]) for o in some if k in o)[max(0, math.ceil(sum(k in o for o in some) * .95) - 1)]:.0f}" for k, _ in names.most_common()))
    sys.exit(0)
mode, rows, out = sys.argv[1], json.load(open(sys.argv[2])), open(sys.argv[3], 'a'); ports = {a.split('=')[0]: a.split('=')[1].split('+') for a in sys.argv[4:]}; servers = [[n, p[0]] for n, p in ports.items()]  # name=port+port: one build in two processes, which take the requests in turns
extra = lambda row: int(row['n']) > 1000  # a supplementary row: read as the others, and in no percentile of production's rows
def kinds_of(rows):
    """The rows of each kind of search in production's table, by what the server has to read for it."""
    some = lambda mode, test: [r for r in rows if not extra(r) and (r['mode'] == 'meaning') == (mode == 'meaning') and test(r)]
    kinds = {'all kinds, one project': some('meaning', lambda r: r['project'] != 'none' and r['kinds'] == 'all'), 'all kinds, every project': some('meaning', lambda r: r['project'] == 'none' and r['kinds'] == 'all'), 'asks alone, one project': some('meaning', lambda r: r['kinds'] == 'ask' and r['project'] != 'none'), 'asks alone, every project': some('meaning', lambda r: r['kinds'] == 'ask' and r['project'] == 'none'),
             'issues alone': some('meaning', lambda r: r['kinds'] == 'issue'), 'several kinds': some('meaning', lambda r: ',' in r['kinds']), 'by words, comments alone': some('words', lambda r: r['kinds'] == 'comment'), 'by words, documents alone': some('words', lambda r: r['kinds'] == 'document'), 'by words, issues alone': some('words', lambda r: r['kinds'] == 'issue')}
    left = [r['n'] for r in rows if not extra(r) and not any(r in held for held in kinds.values())]
    if left or not all(kinds.values()): sys.exit(f"PROVES NOTHING: rows of no kind {left}, kinds of no row {[k for k, v in kinds.items() if not v]}")
    return kinds
DEADLINE = int(os.environ.get('DEADLINE', 10))  # what a timed search may take; one that is asked for its answer alone has longer
SPENT = {}
def spent(body, headers):
    """Keeps what the probe says of the time of the request's own statements, by the id of the search."""
    found = headers.get('Z-Statements') and re.search(r'"search_id":"([^"]*)"', body)
    if found: SPENT[found.group(1)] = (headers['Z-Statements'], headers.get('Z-Spans'))
    return body
def get(port, path, timeout=900, headers={}):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers=headers), timeout=timeout) as a: return a.status, spent(a.read().decode(), a.headers), a.headers.get('Z-Elapsed'), a.headers.get('Z-Embedded')
    except r.HTTPError as e: return e.code, e.read().decode(), e.headers.get('Z-Elapsed'), e.headers.get('Z-Embedded')
    except TimeoutError: return 'closed', '', None, None
    except OSError as e: return ('closed' if isinstance(getattr(e, 'reason', None), TimeoutError) else 'gone'), '', None, None  # cut off by the client's own limit, or a server that is not there
def ask(name, port, target, row, embed=None):
    status, body, ms, held = get(port, target + '&' + u.urlencode({'as_of': row['as_of']}), DEADLINE if mode == 'time' else 900, ({'Z-Embed': str(row['embedding_ms'] if embed is None else embed)} if row['mode'] == 'meaning' and 'keywords_only' not in target else {}) | {'Z-Row': f"{globals().get('turn', 'warm')}/{row['n']}"})
    return (DEADLINE * 1000 if status in ('closed', 'gone') or ms is None else round(float(ms))), status, body, held and float(held)
def hits(body):
    try: return [(h['kind'], h['id']) for h in json.loads(body)['results']]
    except Exception: return None
def total(answer): 
    try: return json.loads(answer)['total']
    except Exception: return None
def at(held, share): held = sorted(held); return held[max(0, math.ceil(len(held) * share) - 1)]
if mode == 'count':  # count <replay.json> <out.jsonl> <name=port>: the real counts of each search, and what is raised where one is short
    pairs = {(r['query'], json.dumps(r.get('vector'))) for r in rows if r['mode'] == 'meaning'}; asked, vectors = {q for q, _ in pairs}, {v for _, v in pairs if v != 'null'}; print(f'VECTORS {len(asked)} different queries by meaning, {len(vectors)} different vectors')
    if not len(asked) == len(vectors) == len(pairs) and not os.environ.get('UNPLANTED'): sys.exit('PROVES NOTHING: a query has no vector of its own')
    name, port = servers[0]; done, short, labelled, raised = {}, [], [], {r['n']: r['raise'] for r in rows if r['raise'] != 1}
    for row in rows:
        key = (row['target'], row['as_of'])
        if key not in done:
            _, status, body, _ = ask(name, port, row['target'], row, 0); words = body
            if row['mode'] == 'meaning':
                _, worded, words, _ = ask(name, port, row['target'] + '&keywords_only=true', row, 0); status = status if worded == 200 else worded
            done[key] = (status, total(body), total(words), '"degraded"' in body)
        status, found, words, degraded = done[key]; row.update(status=status, total=found, total_by_words=words, degraded=degraded)
        under = 0 if extra(row) else max([0] + [(want - have) / want for want, have in ((row['by_words'], words or 0), (row['matching'] if row['union_known'] else 0, found or 0)) if want])
        if not extra(row) and row['words_known'] and not row['by_words'] and words: under = 1.0  # a search of no match by words is one of none
        twice = counted_twice(row); labelled += [(row['n'], found, row['matching'])] if twice else []
        if under or status != 200 or degraded: short.append((round(under, 3), row['n'])); raised[row['n']] = row['raise'] * 1.01 / max(1 - under, 0.1)
        out.write(json.dumps({k: v for k, v in row.items() if k != 'vector'}) + '\n')
        print(f"{'LABEL' if twice else 'MISS' if under else 'COUNT'} row {row['n']} {row['mode']} {row['project']} {row['kinds']}, {row['words']} words: {words} texts by words of {row['by_words']}{'' if row['words_known'] else ' (declared)'}, {found} in all of {row['matching']}{'' if row['union_known'] else ' (an estimate, not held to)'}, {row['found_by_meaning']} by meaning{f', {100 * under:.1f}% under' if under else ''}{'' if status == 200 and not degraded else f' STATUS {status} degraded {degraded}'}")
    over = lambda have, want: sorted((r[have] or 0) / r[want] for r in rows if r[want])
    print(f"MISSES {len(short)} of {len(rows)} rows, the largest undershoot {100 * max([u for u, _ in short] or [0]):.1f}%: {sorted(short, reverse=True)[:20]}; over the wanted number, median and p95: words {at(over('total_by_words', 'by_words'), .5):.2f} and {at(over('total_by_words', 'by_words'), .95):.2f}, in all {at(over('total', 'matching'), .5):.2f} and {at(over('total', 'matching'), .95):.2f}")
    json.dump(raised, open(os.environ['Z_RAISE'], 'w'))
    if labelled: print(f"LABELLED {len(labelled)} of {len(rows)} rows, short only because a text counts twice: {'; '.join(f'row {n}, {have} of {want}' for n, have, want in labelled)}")
    sys.exit(3 if len(short) > len(labelled) else 4 if labelled else 0)
if mode == 'first':  # first <replay.json> <out.jsonl> <name=port>: every row once, on caches that hold only what searches of the present brought in
    mode, together = 'time', int(os.environ.get('TOGETHER', 1))
    for name, port in servers:
        status, text, *_ = get(port, '/_empty')
        if status != 200: print('PROVES NOTHING first', text[:200]); sys.exit(1)
        warm = [get(port, row['target'], 120, {'Z-Embed': '0'})[0] for row in rows]
        with concurrent.futures.ThreadPoolExecutor(together) as pool: held = list(zip(rows, pool.map(lambda row: ask(name, port, row['target'], row), rows)))
        for row, (ms, status, body, _) in held: out.write(json.dumps(dict(server=name, together=together, first=True, n=row['n'], ms=ms, status=status, total=total(body))) + '\n')
        for what, some in [('route ' + route, [h for h in held if h[0]['route'] == route]) for route in sorted({r['route'] for r in rows})] + [('by meaning', [h for h in held if h[0]['mode'] == 'meaning']), ('asks alone, by meaning', [h for h in held if h[0]['mode'] == 'meaning' and h[0]['kinds'] == 'ask'])]:
            ms = [h[1][0] for h in some]; print(f"FIRST {name} {together} at a time, {what}: {len(ms)} reads, {sum(h[1][1] != 200 for h in some)} failed, median {at(ms, .5)}, p95 {at(ms, .95)}, p99 {at(ms, .99)}, slowest {max(ms)} ms, from empty caches after {sum(s == 200 for s in warm)} of {len(warm)} searches of the present", flush=True)
        for row, (ms, status, *_) in sorted(held, key=lambda h: -h[1][0])[:10]: print(f"FIRST SLOWEST {name} {together} at a time, row {row['n']} (the {rows.index(row) + 1}th read): {ms} ms, status {status}, embedding {row['embedding_ms']} of it | {row['mode']} {row['project']} {row['kinds']}, {row['matching']} matches in production")
    sys.exit(0)
took, bad = collections.defaultdict(list), collections.Counter()
FEW = dict(p.split(':') for p in os.environ.get('FEWER', '').split(',') if p)
def report(last):
    for name, every in took.items():
        held = [h for h in every if not extra(h[1])]
        groups = [('all', held), ('by meaning', [h for h in held if h[1]['mode'] == 'meaning']), ('by words alone', [h for h in held if h[1]['mode'] != 'meaning']), ('asks alone, by meaning', [h for h in held if h[1]['kinds'] == 'ask' and h[1]['mode'] == 'meaning']),
                  ('by meaning, every project', [h for h in held if h[1]['mode'] == 'meaning' and h[1]['project'] == 'none']), ('by meaning, one project', [h for h in held if h[1]['mode'] == 'meaning' and h[1]['project'] != 'none'])]
        groups += [('route ' + route, [h for h in held if h[1]['route'] == route]) for route in sorted({h[1]['route'] for h in held})]
        groups += [('SUPPLEMENTARY messages alone, by meaning', [h for h in every if extra(h[1]) and 'named' not in h[1]]), ('NAMING AN ISSUE, as production asks', [h for h in every if 'mix' in h[1]]), ('NAMING AN ISSUE, the others', [h for h in every if 'named' in h[1] and 'mix' not in h[1]]), ('NAMING AN ISSUE, asks and comments of every project', [h for h in every if h[1].get('what', '').startswith('asks and comments')])]
        for what, some in groups:
            ms = [h[0] for h in some]; failed = sum(h[3] != 200 for h in some)
            if ms: print(f"REPLAY {name} {together} at a time, {what}: {len(ms)} reads, {failed} failed, median {at(ms, .5)}, p95 {at(ms, .95)}, p99 {at(ms, .99)}, slowest {max(ms)} ms; less the embedding median {at([h[0] - h[1]['embedding_ms'] for h in some], .5)}, p95 {at([h[0] - h[1]['embedding_ms'] for h in some], .95)}", flush=True)
        if not last: continue
        each = [[h[0] for h in held if h[2] == t and h[1]['mode'] == 'meaning'] for t in sorted({h[2] for h in held})]
        print(f"REPLAY {name} by meaning, each turn: p95 {[at(ms, .95) for ms in each]}, p99 {[at(ms, .99) for ms in each]}")
        by = collections.defaultdict(list)
        for ms, row, *_ in held: by[row['n']].append(ms)
        for n, ms in sorted(by.items(), key=lambda kv: -at(kv[1], .5))[:12]:
            row = next(r for r in rows if r['n'] == n); print(f"SLOWEST {name} row {n}: median {at(ms, .5)} ms, embedding {row['embedding_ms']} of it | {row['mode']} {row['project']} {row['kinds']}, {row['words']} words, {row['matching']} matches in production, there {row['production_ms']} ms")
for n, p in ports.items(): print(f'PROCESSES {n}: {len(p)}')
turns, together = int(os.environ.get('TURNS', 3)), int(os.environ.get('TOGETHER', 1)); shas, pages = collections.defaultdict(dict), collections.defaultdict(dict)
def seen(port):
    status, text, *_ = get(port, '/_count', 5); return json.loads(text) if status == 200 else None
fast, embedded, unasked = [], 0, collections.Counter(); long_before, ended, broke = {p: (seen(p) or {}).get('long', 0) for held in ports.values() for p in held}, collections.Counter(), []
EACH = os.environ.get('EACH')  # a command that is run right before and right after each pass of each program, with '<pass>-before' or '<pass>-after'
SHUFFLE = os.environ.get('SHUFFLE', '')  # a seed: each pass asks all searches in one new order, the same for each program
if SHUFFLE: print(f'ORDER: all {len(rows)} searches together, a new order in each pass from seed {SHUFFLE} and the pass, the same for each program')
for turn in range(turns + 1):
    for name, port in (servers if turn % 2 else servers[::-1]):
        if turn > int(FEW.get(name, turns)): continue
        if EACH and os.system(f'{EACH} {turn}-before'): print('PROVES NOTHING: the command before a pass failed')
        answers = []; mixed = list(enumerate(rows)); SHUFFLE and random.Random(f'{SHUFFLE} {turn}').shuffle(mixed); place = {i: at_place for at_place, (i, _) in enumerate(mixed)} if SHUFFLE else {}
        for part in [mixed] if SHUFFLE else ([r for r in enumerate(rows) if 'named' not in r[1]], [r for r in enumerate(rows) if 'mix' in r[1]], [r for r in enumerate(rows) if 'named' in r[1] and 'mix' not in r[1]]):  # the recorded ones, then those that name an issue as production asks them, then the others that name one
            if not part: continue
            with concurrent.futures.ThreadPoolExecutor(together) as pool: answers += zip((i for i, _ in part), pool.map(lambda one: ask(name, ports[name][one[0] % len(ports[name])], one[1]['target'], one[1]), part))
        if EACH and os.system(f'{EACH} {turn}-after'): print('PROVES NOTHING: the command after a pass failed')
        answers = [a for _, a in sorted(answers, key=lambda a: a[0])]
        for i, (row, (ms, status, body, embedded_for)) in enumerate(zip(rows, answers)):
            if status == 'closed' or ms >= 9_950: ended[ports[name][i % len(ports[name])]] += 1
            if status == 'gone': broke.append(f'the server {name} was gone at row {row["n"]}, pass {turn}')
            if turn: took[name].append((ms, row, turn, status))
            if row['mode'] == 'meaning' and 'keywords_only' not in row['target'] and status == 200 and '"degraded"' not in body:
                if 'named' in row and not embedded_for: unasked[name, row['n']] += 1  # a key alone over one kind is answered without the embedder: the server names no wait, so it owes none
                elif (embedded := embedded + 1) and ms + 1 < row['embedding_ms']: fast.append(f'{name} row {row["n"]}, pass {turn}: {ms} of {row["embedding_ms"]} ms')
            if status != 200 or '"degraded"' in body: bad[(name, status, re.sub(r'\d', '#', body[:80]) if status != 200 else 'degraded')] += 1
            sha = hashlib.sha256(re.sub(r'"took_ms":[0-9]+,?|"search_id":"[^"]*",?', '', body).encode()).hexdigest()[:16]; shas[row['n']][name] = sha; pages[row['n']][name] = hits(body)
            found = re.search(r'"search_id":"([^"]*)"', body)
            out.write(json.dumps(dict(server=name, turn=turn, n=row['n'], ms=ms, status=status, sha=sha, total=total(body), search=found and found.group(1), degraded='"degraded"' in body, why=why(status, body), embedded=embedded_for, **({'place': place[i]} if SHUFFLE else {}), **dict(zip(('statements', 'spans'), SPENT.get(found and found.group(1)) or (None, None))))) + '\n')
    out.flush(); print(f'TURN {turn} done'); report(turn == turns)
    if turn == 0 and os.environ.get('AFTER_FIRST') and os.system(os.environ['AFTER_FIRST']): print('PROVES NOTHING: the command after the first pass failed')
differ = [n for n, held in shas.items() if len(set(held.values())) > 1]
print(f"SAME {len(shas) - len(differ)} of {len(shas)} rows answer the same on {', '.join(n for n, _ in servers)}; others: {differ[:30]}")
for n in differ:
    first = servers[0][0]; was = pages[n].get(first)
    for name, now in pages[n].items():
        if name == first or was == now: continue
        if None in (was, now): print(f'DIFFER row {n} {name}: an answer that is no page'); continue
        new, gone = [h for h in now if h not in was], [h for h in was if h not in now]
        print(f"DIFFER row {n} {name} against {first}: {len(new)} new hits {[h for h in new][:6]}, {len(gone)} gone {gone[:6]}, pages of {len(was)} and {len(now)}{', the same hits in another order' if not new and not gone else ''}")
print('BAD', {str(k): v for k, v in bad.items()} or 'no failed and no degraded search')
for port in long_before:  # a search that was cut off ran at the server for its 10 s, and a server that hangs has no line of it
    for _ in range(40):
        now = seen(port)
        if now is None or now['long'] - long_before[port] >= ended[port]: break
        time.sleep(1)
    if now is None: broke.append(f'the server at port {port} does not answer after the lane')
    elif now['long'] - long_before[port] < ended[port]: broke.append(f'{ended[port]} searches took 10 s or were cut off at port {port}, and the server ran {now["long"] - long_before[port]} for 10 s')
print(f'EMBEDDING {embedded - len(fast)} of {embedded} reads by meaning took at least the embedding delay of their row')
if unasked: print(f'NOT EMBEDDED, searches that name an issue and never asked the embedder: {dict(sorted((f"{a} row {b}", c) for (a, b), c in unasked.items()))}')
if unasked and len({tuple(sorted(b for a, b in unasked if a == name)) for name, _ in servers}) > 1: broke.append('the programs do not leave the embedder out at the same searches')
if fast: broke.append(f'{len(fast)} reads by meaning were over before their own embedding delay, so the lane leaves it out: {fast[:3]}')
if broke: print('PROVES NOTHING:', '; '.join(broke[:6])); sys.exit(1)
if os.environ.get('BLOCKS'):  # for information: the time of each kind of search at each server, and the kinds that are slower than at the first
    slower = collections.defaultdict(list)
    for kind, some in kinds_of(rows).items():
        ns, line, first = {r['n'] for r in some}, [], None
        for name, _ in servers:
            ms = [h[0] for h in took[name] if h[1]['n'] in ns]; mid = at(ms, .5); first = mid if first is None else first; line.append(f'{name} {len(ms)} reads, median {mid}, p95 {at(ms, .95)} ms')
            if mid > first: slower[name].append(f'{kind} {100 * (mid - first) / max(1, first):+.0f}%')
        print(f"KIND {kind}, {len(some)} rows | " + ' | '.join(line), flush=True)
    for name, _ in servers[1:]: print(f"SLOWER kinds at {name} than at {servers[0][0]}, by the median: {', '.join(slower[name]) or 'none'}")
lost, more = [], []
if os.environ.get('EXPLAIN'):
    by = lambda some, share: sorted(some, key=lambda r: r['matching'])[max(0, math.ceil(len(some) * share) - 1)]
    of = lambda project: [r for r in rows if r['mode'] == 'meaning' and r['project'] == project and r['kinds'] == 'all']
    picked = [('largest median', by(of('largest'), .5)), ('largest p95', by(of('largest'), .95)), ('largest most', by(of('largest'), 1)), ('every median', by(of('none'), .5)), ('every p95', by(of('none'), .95))]
    for name, port in servers:
        for what, row in picked:
            ask(name, port, row['target'], row, 0); status, text, *_ = get(port, '/_explain')
            if status != 200 or not json.loads(text): lost.append(f'plan of {what} at {name}'); print('PROVES NOTHING explain', name, what, text[:200]); continue
            plans = json.loads(text); open(f"{os.environ['EXPLAIN']}/explain-{name}-{what.replace(' ', '-')}.json", 'w').write(json.dumps(dict(row=row['n'], matching=row['matching'], plans=plans)))
            print(f"EXPLAIN {name} {what}, row {row['n']}, {row['matching']} matches: " + '; '.join(f"{k} {p[0]['Execution Time']:.0f} ms, plan {p[0]['Planning Time']:.0f}, blocks hit {p[0]['Plan']['Shared Hit Blocks']} read {p[0]['Plan']['Shared Read Blocks']}" for k, p in plans.items()))
if os.environ.get('BLOCKS'):  # for information: what each kind of search reads, from memory or from the disk
    by = lambda some, share: sorted(some, key=lambda r: r['total_wanted'])[max(0, math.ceil(len(some) * share) - 1)]
    for row in rows: row['total_wanted'] = max(row['matching'], row['by_words'])
    groups = {**{kind: [r for r in some if r['total_wanted']] or some for kind, some in kinds_of(rows).items()}, **{f'SUPPLEMENTARY messages alone, row {k}': [q for q in rows if q['n'] == k] for k in sorted({q['n'] for q in rows if extra(q)})}}
    for group, some in groups.items():
        for what, row in {by(some, share)['n']: (what, by(some, share)) for share, what in ((.95, 'p95'), (.5, 'median'))}.values():
            first = None
            for name, port in servers:
                ask(name, port, row['target'], row, 0); status, text, *_ = get(port, '/_explain')
                if status != 200 or not json.loads(text): lost.append(f'blocks of {group}, {what}, at {name}'); print(f"PROVES NOTHING blocks {name} {group}, row {row['n']}: {status} {text[:200]}"); continue
                open(f"{os.environ['EXPLAIN']}/blocks-{name}-row{row['n']}.json", 'w').write(text)
                plans = {k: p[0]['Plan'] for k, p in json.loads(text).items()}; blocks = {k: p['Shared Hit Blocks'] + p['Shared Read Blocks'] for k, p in plans.items()}; n = sum(blocks.values()); first = first or n
                if n > 1.1 * first: more.append(f'{group}, {what}, at {name} {100 * (n - first) / max(1, first):+.0f}%')
                print(f"BLOCKS {group}, {what}, row {row['n']}, {row['matching']} matches | {name}: {n} blocks hit and read {blocks}, {100 * (n - first) / max(1, first):+.0f}% against {servers[0][0]}, temporary {sum(p['Temp Read Blocks'] + p['Temp Written Blocks'] for p in plans.values())}", flush=True)
    print(f"BLOCKS MORE by over 10% than at {servers[0][0]}: {'; '.join(more) or 'none'}")
if lost: print(f'PROVES NOTHING: {len(lost)} figures of plans or blocks are missing, and the database will be gone:', '; '.join(lost[:8])); sys.exit(1)
