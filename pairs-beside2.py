"""pairs-beside.py <recorded list> <out dir> db= side=<the program with the pairs> beside=<the program before it> paired=<numbers that go through the pairs> [gate=22,44,48,94] [rounds=2]: the recorded searches with a phrase through both programs over HTTP, as they were asked: text, kinds, project, past time, by words or by meaning with the recorded vector.
ANSWERS: each body without its two own parts (time, id of the search), as asked and once more by words alone. TIMES: five at once, memory emptied and from memory. PLANS: for the program with the pairs each paired search alone, emptied; the server explains what it ran: which indexes of search_text_versions it asked, how many texts it opened. No word is printed."""
import hashlib, random, statistics as S
from concurrent.futures import ThreadPoolExecutor as Pool

import collections, datetime, json, os, re, signal, subprocess, sys, time, urllib.error, urllib.parse as U, urllib.request
opt = dict(a.split('=', 1) for a in sys.argv[3:]); OUT = sys.argv[2]; out = open(os.path.join(OUT, 'near.jsonl'), 'w'); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DB = opt['db']; dsn = U.urlunsplit(p._replace(path='/' + DB)); side = opt['side']
BIN = opt.get('bin', f'/work/tmp/bins/own{side}.test'); DIR = opt.get('dir', f'/work/tmp/own{side}/packages/envoy/internal/dispatch/api/tests/ztester'); LOG = opt.get('log', os.environ.get('RESTORED', '/work/tmp/restored') + '/server.log'); PORT = int(opt.get('port', 18207)); TIMES, LIMIT = int(opt.get('times', 5)), float(opt.get('limit', 1000)); STOP = os.path.join(OUT, 'stop-serving')
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\x1f'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', re.sub(r"'[^']{24,}'", "'…'", g.stderr)[:300], flush=True); sys.exit(2)
    return [l.split('\x1f') for l in g.stdout.split('\n') if l]
def serve(name, BIN=BIN, DIR=DIR):
    if os.path.exists(STOP): os.remove(STOP)
    f = open(os.path.join(OUT, name + '.log'), 'w'); env = dict(os.environ, Z_POOL='48', Z_DB=DB, Z_PORT=str(PORT), Z_REPLAY=sys.argv[1], Z_OWN_BOUND='1', Z_STOP=STOP)
    s = subprocess.Popen([BIN, '-test.v', '-test.timeout', '0', '-test.run', '^TestTesterServe$'], cwd=DIR, env=env, stdout=f, stderr=subprocess.STDOUT, start_new_session=True)
    for _ in range(600):
        try: urllib.request.urlopen(f'http://127.0.0.1:{PORT}/_count', timeout=2); return s
        except OSError: time.sleep(.5)
        if s.poll() is not None: break
    print('PROVES NOTHING: the program does not serve:', ' | '.join(l.strip()[:200] for l in open(f.name, errors='replace') if re.search('panic|FAIL|_test.go:', l))[:900], flush=True); sys.exit(2)
def down(s):
    open(STOP, 'w').close()
    try: s.wait(60)
    except subprocess.TimeoutExpired: os.killpg(s.pid, signal.SIGKILL); s.wait()
LAST = [None]
def ask(route, when, who):
    target = route + ('?' + U.urlencode(dict(as_of=when)) if when else ''); t = time.monotonic()
    try: r = urllib.request.urlopen(urllib.request.Request(f'http://127.0.0.1:{PORT}{target}', headers={'Z-As': who}), timeout=120); code = r.status; body = r.read(); head = r.headers
    except urllib.error.HTTPError as e: code, body, head = e.code, e.read(), e.headers
    ms = (time.monotonic() - t) * 1000; LAST[0] = (code, body)
    try: a = json.loads(body); n = len(a if isinstance(a, list) else a.get('items') or a.get('asks') or [])
    except ValueError: a, n = {}, -1
    return dict(ms=ms, code=code, items=n, bytes=len(body), said=(a.get('code') or a.get('error') or '') if isinstance(a, dict) and code != 200 else '', statements=head.get('Z-Statements', ''))
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = [['z_places']]
SMALL = opt.get('small') == 'yes'
if (psql('show debug_io_direct') or [['']])[0][0] != 'data' and not SMALL: print('PROVES NOTHING: the reads are not direct, so the machine would keep the pages'); sys.exit(2)
def emptied(): psql('checkpoint;'); psql(f'select {where[0][0]}.pg_buffercache_evict_all();')
at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]
other = opt['beside']; place = lambda n: (opt.get('bin', f'/work/tmp/bins/own{n}.test'), opt.get('dir', f'/work/tmp/own{n}/packages/envoy/internal/dispatch/api/tests/ztester'))
rows = json.load(open(sys.argv[1])); PAIRED = opt['paired'].split(','); asked = []
for r in rows:
    if '"' in r['query'] and r.get('as_of') and len(re.findall(r'\w+', r['query'])) < 100: asked.append(dict(n=str(r['n']), back='', one=False, paired=str(r['n']) in PAIRED, target=r['target'] + '&' + U.urlencode(dict(as_of=r['as_of']))))
if opt.get('most'): asked = [x for x in asked if x['paired']] + [x for x in asked if not x['paired']][:int(opt['most'])]  # a short try
if sum(x['paired'] for x in asked) != len(PAIRED): print('PROVES NOTHING: a paired search is not in the list'); sys.exit(2)
print(f"DATABASE {DB}: {psql('select count(*), max(version) from public.schema_migrations')[0]} migrations; {len(asked)} recorded searches with a phrase, {len(PAIRED)} of them through the pairs, five at once", flush=True)
OWN = re.compile(rb'"took_ms":[0-9]+,?|"search_id":"[^"]*",?')  # the two parts of an answer that are its own each time
took = collections.defaultdict(list); bodies = {}; sent = collections.defaultdict(list); pids = collections.defaultdict(list)
def one(x):
    t = time.monotonic()
    try: r = urllib.request.urlopen(urllib.request.Request(f'http://127.0.0.1:{PORT}{x["target"]}', headers={'Z-As': 'alice', 'Z-Embed': '0'}), timeout=120); code, body, head = r.status, OWN.sub(b'', r.read()), r.headers
    except urllib.error.HTTPError as e: code, body, head = e.code, e.read(), e.headers
    return dict(ms=(time.monotonic() - t) * 1000, code=code, body=body, statements=head.get('Z-Statements', ''), spans=head.get('Z-Spans', ''))
def whole(name, how, count):
    with Pool(5) as p: got = list(p.map(one, asked))
    if count:
        for x, g in zip(asked, got):
            took[name, how, x['n']].append(g['ms'] if g['code'] == 200 else 120000.0); sent[name].append(g['statements']); pids[name].append(len({v.split(':')[1] for v in g['spans'].split() if v.count(':') >= 3 and not v.startswith('embed')})); b = (g['code'], hashlib.md5(g['body']).hexdigest()); bodies.setdefault((name, x['n']), set()).add(b); out.write(json.dumps(dict(side=name, how=how, n=x['n'], back=x['back'], one=x['one'], ms=g['ms'], code=g['code'], md5=b[1], bytes=len(g['body']), statements=g['statements'], spans=g['spans'])) + '\n')
            if (name, x['n']) not in whole.kept: whole.kept[name, x['n']] = g['body']
        v = [g['ms'] for g in got]; print(f"PASS {name}, {how}: middle {at(v, .5):.0f}, 95 of 100 {at(v, .95):.0f}, largest {max(v):.0f} ms, over 1 s {sum(a > 1000 for a in v)}, answered 200 {sum(g['code'] == 200 for g in got)} of {len(got)}", flush=True); out.flush()
whole.kept = {}
for turn in range(int(opt.get('rounds', 2))):
    for name in (other, side, side, other):
        s = serve(f'{name}{turn}', *place(name))
        try: emptied(); whole(name, 'emptied', True); whole(name, 'from memory', False); whole(name, 'from memory', True)
        finally: down(s)
slower = []
for how in ('emptied', 'from memory'):
    for part, pick in (('through the pairs', lambda x: x['paired']), ('the others', lambda x: not x['paired'])):
        xs = [x for x in asked if pick(x)]; b, a = ([S.median(took[n, how, x['n']]) for x in xs] for n in (other, side)); print(f"PAIRS, {how}, {part} ({len(xs)}), before -> with the pairs: middle {at(b, .5):.0f} -> {at(a, .5):.0f} ({at(a, .5) / at(b, .5):.2f}), 95 of 100 {at(b, .95):.0f} -> {at(a, .95):.0f} ({at(a, .95) / at(b, .95):.2f}), largest {max(b):.0f} -> {max(a):.0f}, over 1 s {sum(v > 1000 for v in b)} -> {sum(v > 1000 for v in a)}, over 2.5 s {sum(v > 2500 for v in b)} -> {sum(v > 2500 for v in a)} | slower by 15 % and 50 ms: {', '.join(f"{x['n']} {u:.0f} {v:.0f}" for x, u, v in zip(xs, b, a) if v > 1.15 * u and v > u + 50) or 'none'}", flush=True)
def parts(t):
    try: v = json.loads(t); return v if isinstance(v, dict) else {'list': v}
    except ValueError: return {'text': hashlib.md5(t).hexdigest()}
same = sum(bodies[other, x['n']] == bodies[side, x['n']] and len(bodies[side, x['n']]) == 1 for x in asked); keys = collections.Counter()
for x in asked:
    u, v = parts(whole.kept[other, x['n']]), parts(whole.kept[side, x['n']])
    for k in set(u) | set(v): keys[k] += u.get(k) != v.get(k)
print(f"ANSWERS, as asked: {same} of {len(asked)} the same, each program steady over its rounds | parts that differ: {', '.join(f'{k} {n}' for k, n in keys.items() if n) or 'none'} | searches: {', '.join(x['n'] for x in asked if not (bodies[other, x['n']] == bodies[side, x['n']] and len(bodies[side, x['n']]) == 1)) or 'none'}", flush=True)
words = {}
def hits_(t):
    v = json.loads(t); return v if isinstance(v, list) else v.get('results')
for name in (other, side):
    s = serve(name + 'words', *place(name))
    try:
        with Pool(5) as p: got = list(p.map(one, [dict(x, target=x['target'] + ('' if 'keywords_only' in x['target'] else '&keywords_only=true')) for x in asked]))
        for x, g in zip(asked, got): words[name, x['n']] = (g['code'], g['body'])
    finally: down(s)
alike = sum(words[other, x['n']] == words[side, x['n']] for x in asked); some = sum(words[side, x['n']][0] == 200 and bool(hits_(words[side, x['n']][1])) for x in asked); print(f"ANSWERS, by words alone: {alike} of {len(asked)} the same, {some} with a result | searches: {', '.join(x['n'] for x in asked if words[other, x['n']] != words[side, x['n']]) or 'none'}", flush=True)
NAMES = {'session_preload_libraries': "'auto_explain'", 'auto_explain.log_min_duration': '0', 'auto_explain.log_analyze': 'on', 'auto_explain.log_timing': 'off', 'auto_explain.log_buffers': 'on', 'auto_explain.log_format': "'json'", 'auto_explain.log_parameter_max_length': '0'}
def walk(n, sub=''):
    sub = n.get('Subplan Name') or sub; yield n, sub
    for c in n.get('Plans', []): yield from walk(c, sub)
psql('set statement_timeout = 0; ' + ' '.join(f'alter database {DB} set {k} = {v};' for k, v in NAMES.items())); told = collections.Counter(); wrong = []
try:
    for name in (side, other):
        s = serve(name + 'explained', *place(name))
        try:
            for x in asked:
                if not x['paired'] or name == other and x['n'] not in opt.get('gate', '22,44,48,94').split(','): continue
                emptied(); start = os.path.getsize(LOG); g = one(dict(x, target=x['target'] + ('' if 'keywords_only' in x['target'] else '&keywords_only=true'))); time.sleep(.6); text = open(LOG, errors='replace'); text.seek(start); text = text.read(); ix = collections.Counter(); opened = matched = disk = blocks = seen = 0
                for m in re.finditer(r'duration: ([\d.]+) ms  plan:\n', text):
                    try: plan, _ = json.JSONDecoder().raw_decode(text[m.end():].lstrip())
                    except ValueError: continue
                    nodes = list(walk(plan['Plan'])); mine = [n for n, _ in nodes if n.get('Relation Name') == 'search_text_versions' or str(n.get('Index Name', '')).startswith('search_text_versions')]
                    if not any('search_text_versions_search' == n.get('Index Name') or 'word_pairs' in str(n.get('Index Name', '')) for n in mine): continue
                    seen += 1; disk += plan['Plan'].get('Shared Read Blocks', 0); blocks += plan['Plan'].get('Shared Read Blocks', 0) + plan['Plan'].get('Shared Hit Blocks', 0)
                    for n in mine:
                        if n.get('Index Name') and n['Actual Loops']: ix[n['Index Name'].removeprefix('search_text_versions_')] += n['Actual Loops'] * n['Actual Rows']
                        if n['Node Type'] == 'Bitmap Heap Scan' and n['Actual Loops']: matched += n['Actual Loops'] * n['Actual Rows']; opened += n['Actual Loops'] * (n['Actual Rows'] + n.get('Rows Removed by Filter', 0) + n.get('Rows Removed by Index Recheck', 0))
                other_ = [k for k, v in ix.items() if k in ('pkey', 'item_start') and v > 5000]; pairs_ = any('word_pairs' in k for k in ix); told[name, pairs_, bool(other_)] += 1
                if name == side and (not pairs_ or other_): wrong.append(x['n'])
                out.write(json.dumps(dict(plan=x['n'], side=name, ms=g['ms'], statements=seen, disk=disk, blocks=blocks, found=dict(ix), rows=opened, left=matched)) + '\n'); out.flush()
                print(f"PLAN {x['n']}, {name}: {g['ms']:.0f} ms by words alone with the explaining, code {g['code']} | {seen} statements of texts, blocks {blocks:,}, from disk {disk:,} | rows read {opened:,.0f}, texts opened {matched:,.0f} | indexes, rows found: " + ', '.join(f'{k} {v:,.0f}' for k, v in ix.most_common()), flush=True)
        finally: down(s)
finally: psql(''.join(f'alter database {DB} reset {v};' for v in NAMES))
print(f"PLANS: with the pairs {told[side, True, False]} of {len(PAIRED)} ask the index of pairs and read no index whole by kind or beginning | not so: {', '.join(wrong) or 'none'} | the program before asks the pairs in {told[other, True, False] + told[other, True, True]} of {sum(v for (n, _, _), v in told.items() if n == other)}", flush=True)
sys.exit(0 if same == alike == len(asked) and not wrong else 1)
