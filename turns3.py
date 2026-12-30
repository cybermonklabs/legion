"""turns3.py time|same|text <places.json> <out.jsonl> <name=port> ...: every read to each server in turns."""
import collections, hashlib, json, os, re, sys, time, urllib.parse as u, urllib.request as r
mode, places, out = sys.argv[1], json.load(open(sys.argv[2])), open(sys.argv[3], 'a'); servers = [a.split('=') for a in sys.argv[4:]]
counts = {}
def get(port, path, timeout=900):
    try:
        with r.urlopen(f'http://127.0.0.1:{port}{path}', timeout=timeout) as a: return a.status, a.read().decode(), a.headers.get('Dispatch-As-Of-Absent') or ''
    except r.HTTPError as e: return e.code, e.read().decode(), ''
def ask(name, port, target, at):
    if name not in counts: counts[name] = json.loads(get(port, '/_count')[1])['count']
    path = target + ('&' if '?' in target else '?') + u.urlencode({'as_of': at})
    status, body, absent = get(port, path)
    seen = json.loads(get(port, f'/_elapsed?after={counts[name]}')[1]); counts[name] = seen['count']
    return seen['elapsed'], status, re.sub(r'"took_ms":[0-9]+,?|"search_id":"[^"]*",?', '', body), absent
def top(port):
    if mode != 'time': return None
    held = sorted(json.loads(get(port, '/_sent')[1]) or [], key=lambda s: -s['ms'])[:2]; return [(s['pid'], round(s['ms']), s['sql'][:24]) for s in held]
def hits(answer):
    try: return [(r['kind'], r['id']) for r in json.loads(re.sub(r',\s*}', '}', answer[2])).get('results') or []]
    except Exception: return None
def lawful(held, base, one, exact, size=50):
    """The rule of Verification v41 for a pair that differs: '' where it holds, else what breaks it. Each arm of
    the head is exact, and the oracle is the base with nothing but its order made exact, so an answer that is not
    the base's must be the oracle's: its hits, order, scores, total and reachable."""
    if held[one] == held[exact]: return ''
    b, h, e = hits(held[base]), hits(held[one]), hits(held[exact])
    if None in (b, h, e): return 'an answer that is no list of hits'
    if held[base][:2] != held[one][:2]: return 'another status or another set of absent members'
    return f"not the oracle's answer: {len([x for x in h if x not in e])} hits that it does not give here, {len([x for x in b if x not in h])} hits of the base gone, {len([x for x in b if x not in h and x in e])} of them the oracle's too"
def pressure():
    held = {}
    for kind in ('cpu', 'io'):
        try: held[kind] = int(re.search(r'some .*total=(\d+)', open(f'/proc/pressure/{kind}').read()).group(1)) // 1000
        except Exception: held[kind] = 0
    return held
def of(took):
    took = sorted(took); return dict(median=(took[(len(took) - 1) // 2] + took[len(took) // 2]) / 2, p19=took[max(0, len(took) * 19 // 20 - 1)], slowest=took[-1], n=len(took))
times = [(n, places['times'][n]) for n in (os.environ.get('AT') or '8 minutes,recent,middle,early').split(',')]
PAIRS = json.load(open(os.environ['PAIRS'])) if os.environ.get('PAIRS') else None
ONLY = [s for s in os.environ.get('SHAPES', '').split(',') if s]
def day_before(at, days=1):
    import datetime; t = datetime.datetime.fromisoformat(at.replace('Z', '+00:00')); return (t - datetime.timedelta(days=days)).strftime('%Y-%m-%dT%H:%M:%SZ')
f = places.get('filters', {})
shapes = lambda at: {'no filter': '', 'largest project': '&project=' + f['project'], 'asks alone': '&kind=ask', 'one author': '&author=' + f['author'], 'one status': '&status=' + f['status'],
                     'changed in 24 hours': '&updated_since=' + u.quote(day_before(at)), 'smallest project': '&project=' + f['smallest'], 'documents alone': '&kind=document', 'rarest author': '&author=' + f['rare_author'], 'author of nothing': '&author=' + f['no_author'], 'rarest status': '&status=' + f['rare_status'],
                     'messages alone': '&kind=message', 'author and project': '&author=' + f['author'] + '&project=' + f['project'], 'status and project': '&status=' + f['status'] + '&project=' + f['project'], '24 hours and project': '&updated_since=' + u.quote(day_before(at)) + '&project=' + f['project'],
                     'asks in project': '&kind=ask&project=' + f['project'], 'messages in project': '&kind=message&project=' + f['project'],
                     'ten days and project': '&updated_since=' + u.quote(day_before(at, 10)) + '&project=' + f['project'], 'rarest status and project': '&status=' + f['rare_status'] + '&project=' + f['project'], 'middle project': '&project=' + f['middle_project'], 'author and middle project': '&author=' + f['author'] + '&project=' + f['middle_project'], 'status and middle project': '&status=' + f['status'] + '&project=' + f['middle_project'],
                     '24 hours and middle project': '&updated_since=' + u.quote(day_before(at)) + '&project=' + f['middle_project']}
def report(tag, name_at, took, base):
    line = ' | '.join(f"{n} {v['median']:.0f}/{v['p19']:.0f}/{v['slowest']:.0f}" for n, v in ((n, of(t)) for n, t in took.items()))
    b = of(took[base])['median']; more = ', '.join(f"{n} {100 * (of(t)['median'] / b - 1):+.0f}%" for n, t in took.items() if n != base)
    print(f"{tag} {name_at:<34} of {len(took[base])}: {line} | against {base}: {more}", flush=True)
if mode == 'plan':
    queries, worse, counted = json.loads(get(servers[0][1], '/_queries')[1]), [], collections.Counter()
    for at_name, at in times:
        for shape, more in shapes(at).items():
            if os.environ.get('PLAN_ONLY', '') not in shape or shape == 'documents alone' or ONLY and shape not in ONLY: continue
            for query in queries[:int(os.environ.get('PLAN_QUERIES', 3))]:
                plans = {}
                for name, port in servers:
                    if not os.environ.get('PLAN_KEPT'): ask(name, port, '/api/v1/search/results?limit=50&q=' + u.quote(query) + more, at)
                    status, body, _ = get(port, '/_plan?' + u.urlencode({'name': f'{at_name}|{shape}|{query}'}))
                    if status != 200: print('PROVES NOTHING plan', name, at_name, shape, status, body[:200]); body = '{}'
                    plans[name] = json.loads(body)
                out.write(json.dumps(dict(at=at_name, shape=shape, query=query, plans=plans)) + '\n')
                for kind in ('ask_part', 'message_block', 'issue'):
                    ways = {n: p.get(kind, 'not read').split(',')[0] for n, p in plans.items()}; counted[(shape, at_name, kind, ' / '.join(ways.values()))] += 1
                    if ways[servers[0][0]] == 'exact sort' and any(w == 'vector index' for w in ways.values()): worse.append((shape, at_name, kind, query, {n: p.get(kind) for n, p in plans.items()}))
    for key, n in sorted(counted.items()): print('PLAN', *key, 'x', n)
    for one in worse: print('LOST THE EXACT SORT', *one)
    if os.environ.get('ROWS'):
        for shape, at_name, query in sorted({(o[0], o[1], o[3]) for o in worse if str(o[4].get('head')).startswith('vector')}) + [(s, a, queries[0]) for s in (ONLY or ['largest project'])[:1] for a, _ in times[:1]]:
            kept = {}
            for name, port in servers:
                status, body, _ = get(port, '/_rows?' + u.urlencode({'name': f'{at_name}|{shape}|{query}'})); kept[name] = json.loads(body) if status == 200 else f'PROVES NOTHING {status} {body[:160]}'
            print('KEPT', shape, at_name, {k: {n: (int(v.get(k, -1)) if isinstance(v, dict) else v) for n, v in kept.items()} for k in ('ask_part', 'message_block')}, flush=True)
    if os.environ.get('TURNED'): json.dump(sorted({(o[0], o[1]) for o in worse if str(o[4].get('head')).startswith('vector')}), open(os.environ['TURNED'], 'w'))
    room = {}; out.flush()
    for l in open(sys.argv[3]):
        d = json.loads(l)
        for n, p in d['plans'].items():
            for kind, text in p.items():
                m = re.match(r'exact sort, estimate (\d+), the other way vector index (\d+)', text)
                if m: room.setdefault(n, []).append((100 * (int(m[2]) / max(1, int(m[1])) - 1), d['shape'], d['at'], kind, int(m[1]), int(m[2])))
    for n, held in room.items():
        for one in sorted(held)[:6]: print(f'ROOM {n}: the walk is estimated {one[0]:+.2f}% over the sort:', *one[1:])
    print(f'PLAN done: {sum(counted.values())} arms, {len(worse)} exact at {servers[0][0]} and by the index elsewhere')
    sys.exit()
if mode in ('time', 'same'):
    queries = json.loads(get(servers[0][1], '/_queries')[1])[:int(os.environ.get('QUERIES', 99))]
    EXACT, judged, counts_of = os.environ.get('EXACT'), collections.Counter(), collections.Counter()
    pairs = different = marked = found = 0
    names = [n for n, _ in servers]; twice = [n for n in names if n + '-again' in names]
    def apart(took): return {n: 100 * (of(took[n + '-again'])['median'] / of(took[n])['median'] - 1) for n in twice}
    todo = collections.deque((at_name, at, shape, more, 1) for at_name, at in times for shape, more in shapes(at).items()
                             if not (mode == 'time' and shape in ('smallest project', 'documents alone') or shape in os.environ.get('SKIP', '').split(',') or ONLY and shape not in ONLY or PAIRS is not None and [shape, at_name] not in PAIRS))
    cannot = []
    while todo:
        at_name, at, shape, more, attempt = todo.popleft()
        if True:
            took, sent, before = collections.defaultdict(list), collections.defaultdict(list), pressure()
            for words in ('', '&keywords_only=true') if mode == 'same' and not os.environ.get('MEANING_ALONE') else ('',):
                for query in queries[:4] if mode == 'time' else queries:
                    target, held = '/api/v1/search/results?limit=50&q=' + u.quote(query) + more + words, {}
                    for turn in range(6 if mode == 'time' else 1):
                        for name, port in servers if turn % 2 else servers[::-1]:
                            ms, status, body, absent = ask(name, port, target, at)
                            for again in range(3):
                                if '"degraded":"' not in body: break
                                marked += 1; ms, status, body, absent = ask(name, port, target, at)
                            if turn or mode == 'same': took[name].append(ms); sent[name].append(top(port))
                            else: top(port)
                            if status != 200: print(f'PROVES NOTHING {name} {at_name} {shape}: {status} {body[:200]}')
                            held[name] = (status, absent, body)
                    if mode == 'same':
                        pairs += 1; found += held[servers[0][0]][2].count('"kind":'); same = len(set(held.values())) == 1; different += not same
                        out.write(json.dumps(dict(at=at_name, shape=shape, words=words, query=query, same=same, ms={n: took[n][-1] for n in took}, unlike=[n for n in held if held[n] != held[servers[0][0]]], bytes=len(held[servers[0][0]][2]), comments=[r['id'] for r in json.loads(held[servers[0][0]][2].replace(',}', '}')).get('results', []) if r['kind'] == 'comment'][:1], sha={n: hashlib.sha256(repr(v).encode()).hexdigest()[:16] for n, v in held.items()}, status={n: v[0] for n, v in held.items()}, degraded=[n for n, v in held.items() if '"degraded":"' in v[2]], answers=None if same else held)) + '\n')
                        if EXACT and not words and shape != 'documents alone' and os.environ.get('PLANS') and (not same or os.environ['PLANS'] == 'all'):
                            ways = {}
                            for n, port in servers:
                                state, plan, _ = get(port, '/_plan?' + u.urlencode({'name': f'{n}-{pairs}'})); ways[n] = {k: v.split(',')[0] for k, v in json.loads(plan).items()} if state == 200 else plan[:120]
                                if state != 200: print(f'PROVES NOTHING plan of {n}: {state} {plan[:200]}')
                            walks = 'vector index' in str(ways[servers[0][0]]); counts_of['a pair that differs, walked' if walks and not same else 'a pair that differs, NOT walked' if not same else 'a pair alike'] += 1
                            print('PLANS' if same or walks else 'UNEXPLAINED', at_name, shape, query, '|', ' | '.join(f'{n} {w}' for n, w in ways.items()), flush=True)
                        if not same and EXACT:
                            for n in held:
                                if n in (servers[0][0], EXACT) or held[n] == held[servers[0][0]]: continue
                                why = lawful(held, servers[0][0], n, EXACT); b, h = hits(held[servers[0][0]]) or [], hits(held[n]) or []
                                judged[(n, 'wrong' if why else 'only right new hits')] += 1
                                print('WRONG' if why else 'NEWHITS', n, at_name, shape, words, query, why or f'{len([x for x in h if x not in b])} new, {len([x for x in b if x not in h])} moved off a page of {len(h)}')
                        elif not same: print('DIFFER', at_name, shape, words, query, {n: v[2][:300] for n, v in held.items()})
            if mode == 'same' and os.environ.get('SAMETIME'): report('SAMETIME', f'{shape}, {at_name}', took, servers[0][0])
            if mode == 'time':
                after = pressure(); off = {n: round(v, 1) for n, v in apart(took).items() if abs(v) > 5}; report('AGAIN' if off else 'SEARCH', f'{shape}, {at_name}', took, servers[0][0])
                if off and attempt < 3: todo.append((at_name, at, shape, more, attempt + 1))
                elif off: cannot.append((shape, at_name, off))
                out.write(json.dumps(dict(at=at_name, shape=shape, attempt=attempt, counts=not off, took=took, sent=sent, waited={k: after[k] - before[k] for k in after})) + '\n')
    for one_ in cannot: print('CANNOT TELL', *one_)
    if EXACT: print('JUDGED', dict(judged) or 'no pair differs')
    if counts_of: print('PLANNED', dict(counts_of), 'where main walks the vector index, or does not')
    print(f'{mode.upper()} done: {pairs} pairs, {different} differ, {found} hits, {marked} degraded and sent again')
    print(f'ASKED AGAIN {marked} answers that came back degraded')
else:
    pairs = different = 0
    for name_, target in places['texts']:
        for at_name, at in times:
            took, held, before = collections.defaultdict(list), {}, pressure()
            for turn in range(21 if name_ in places['timed'] else 1):
                for name, port in servers if turn % 2 else servers[::-1]:
                    ms, status, body, absent = ask(name, port, target, at)
                    if turn or name_ not in places['timed']: took[name].append(ms)
                    if status != 200: print(f'PROVES NOTHING {name} {at_name} {name_}: {status} {body[:200]}')
                    if turn and held[name] != (status, absent, body): print('DIFFER from itself', name, name_, at_name)
                    held[name] = (status, absent, body)
            pairs += 1; same = len(set(held.values())) == 1; different += not same
            if not same: print('DIFFER', at_name, name_, target, {n: v[2][:400] for n, v in held.items()})
            if name_ in places['timed']: report('TEXT', f'{name_}, {at_name}', took, servers[0][0])
            out.write(json.dumps(dict(at=at_name, name=name_, target=target, same=same, took=took, asks=held[servers[0][0]][2].count('"state":"'), copies=held[servers[0][0]][2].count('"copied_from":"'), sha={n: hashlib.sha256(repr(v).encode()).hexdigest()[:16] for n, v in held.items()})) + '\n')
    print(f'TEXT done: {pairs} pairs, {different} differ')
