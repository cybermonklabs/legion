"""prio.py <dsn> <out.jsonl> main=<port> before=<port> walk=<port> broken=<port>: lists by priority at past times where priorities are inherited, each server against main byte for byte, and every list's keys against a reckoning from the events alone. The broken build is walk without the parents that a list does not hold and that have no priority themselves: it must differ, and in filtered lists alone."""
import collections, datetime, json, subprocess, sys, urllib.parse as u, urllib.request as r
dsn, out, servers = sys.argv[1], open(sys.argv[2], 'w'), dict(a.split('=') for a in sys.argv[3:])
def sql(text):
    done = subprocess.run(['psql', dsn, '-qXAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-c', text], capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:300]}')
    return [l.split('\t') for l in done.stdout.splitlines()]
def get(port, path):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': 'alice'}), timeout=120) as a: return a.status, a.read().decode(), a.headers.get('Dispatch-As-Of')
    except r.HTTPError as e: return e.code, e.read().decode(), None
STATE = "('issue.created', 'issue.updated', 'issue.closed')"
project = {k: p for k, p in sql('select key, project_key from public.issues')}; born = {k: t for k, t in sql("select key, to_char(created_at at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from public.issues")}
events = collections.defaultdict(list)
for key, at, pr, parent, closed in sql(f"select e.issue_key, to_char(e.created_at at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"'), coalesce(e.payload->>'priority', ''), coalesce(e.payload->>'parent', ''), coalesce(e.payload->>'closed_at', '') from public.events e where e.type in {STATE} order by e.issue_key, e.seq"): events[key].append((at, pr, parent, closed))
now = {k: v[-1] for k, v in events.items()}; stamps = sorted(e[0] for v in events.values() for e in v); cuts = [stamps[len(stamps) * i // 12] for i in range(1, 12)]
parents = {e[2] for v in events.values() for e in v if e[2]}; turned = sorted((v[i][0], k) for k, v in events.items() if k in parents for i in range(1, len(v)) if v[i][1:3] != v[i - 1][1:3])
shift = lambda t, us: (datetime.datetime.strptime(t, '%Y-%m-%dT%H:%M:%S.%fZ') + datetime.timedelta(microseconds=us)).strftime('%Y-%m-%dT%H:%M:%S.%fZ')
for i in (1, 3, 5): t = turned[len(turned) * i // 6][0]; cuts += [shift(t, -1), t]
def then(cut):
    held = {}
    for k, v in events.items():
        if born[k] > cut: continue
        past = [e for e in v if e[0] <= cut]
        if past: held[k] = past[-1]
    return held
def nearest(held, key):
    way, at = [], key
    while at in held and len(way) <= 32:
        way.append(at)
        if held[at][1] != '': return held[at][1], way
        at = held[at][2]
    return None, way
P = [p for p in ('PRIOB', next(v for v in project.values() if v not in ('PRIOB', 'PADDOC')))]
kinds = [('', lambda k, h: True), ('&open=true', lambda k, h: h[k][3] == ''), *((f'&project={p}', lambda k, h, p=p: project[k] == p) for p in P), (f'&project={P[0]}&open=true', lambda k, h: project[k] == P[0] and h[k][3] == '')]
asks = [('priority=0', {'0'}), ('priority=1', {'1'}), ('priority=2', {'2'}), ('priority=3', {'3'}), ('priority=0&priority=1', {'0', '1'}), ('priority=none', {None}), ('priority=2&priority=none', {'2', None})]
unlike, wrong, count, reads, broke = collections.defaultdict(list), [], collections.Counter(), 0, collections.Counter()
for cut in cuts:
    held = then(cut); near = {k: nearest(held, k) for k in held}
    for more, keep in kinds:
        for ask, wanted in asks:
            want = {k for k in held if near[k][0] in wanted and keep(k, held)}
            for k in want:
                up = near[k][1][1:]
                if near[k][0] is not None and up:
                    count['inherited'] += 1; count['over two levels or more'] += len(up) >= 2; outside = any(not keep(a, held) and held[a][1] == '' for a in up); count['through a parent that the list does not hold and that has none itself'] += outside
                    count['from a parent that the list does not hold'] += not keep(up[-1], held); count['through a parent that changed after the past time'] += any(held[a][1:3] != now[a][1:3] for a in up)
            for page in ('', '&limit=50'):
                path = f'/api/v1/issues?{ask}{more}{page}&as_of={u.quote(cut)}'; got = {s: get(p, path) for s, p in servers.items()}; reads += 1
                if got['main'][0] != 200 or not got['main'][2]: sys.exit(f"PROVES NOTHING: {path}: {got['main'][0]} {got['main'][1][:200]}")
                for s in servers:
                    if got[s][:2] != got['main'][:2]: unlike[s].append((ask + more + page, cut)); broke[more or 'every project'] += s == 'broken'
                if not page:
                    body = json.loads(got['main'][1]); body = body if isinstance(body, list) else body.get('issues', body.get('items')); keys = {x['key'] for x in body}; count['issues listed'] += len(keys)
                    if keys != want: wrong.append((path[:110], sorted(keys - want)[:3], sorted(want - keys)[:3]))
                out.write(json.dumps(dict(path=path, listed=len(want), unlike=[s for s in servers if got[s][:2] != got['main'][:2]])) + '\n')
print(f'PRIO {reads} lists at {len(cuts)} past times on each of {len(servers)} servers; cases among the wanted issues: {dict(count)}')
print(f'PRIO main against the reckoning from the events: {len(wrong)} lists of {reads // 2} hold other issues {wrong[:3]}')
for s in servers:
    if s != 'main': print(f'PRIO {s} against main, byte for byte: {reads - len(unlike[s])} of {reads} alike; unlike {unlike[s][:3]}')
print(f'PRIO the broken build differs in {len(unlike["broken"])} lists: {dict(broke)}')
bad = [k for k in ('over two levels or more', 'through a parent that the list does not hold and that has none itself', 'from a parent that the list does not hold', 'through a parent that changed after the past time') if not count[k]]
bad += [f'{s} differs' for s in ('before', 'walk') if unlike[s]] + (['main is not what the events say'] if wrong else []) + ([] if unlike['broken'] else ['the break was not seen']) + (['the break shows where the list holds every parent'] if broke['every project'] else [])
print('PRIO VERDICT', 'fail: ' + '; '.join(bad) if bad else 'pass'); sys.exit(1 if bad else 0)
