"""repair-speed.py <list> <folder> db= [questions=6] [days=0.0417,1,7,30] [passes=3] [limit=60]: the repair of a document's older versions (#22400), its speed alone, with JIT off as on each connection of Dispatch.
RULE of the architect, fixed on 2 January 06:00Z, its set named at 07:27Z before this run: of all searches of one memory state together, at the middle and at the slowest at most 15 % slower than before, an hour to 30 days back, with and without an author. Each single one that is 15 % and 50 ms slower is named.
before: main as the repair found it. one: the repair. words-documents: the documents' part of a search. alone-held: the whole statement of a search by words alone. author-whole: the one statement of a search that names an author (a real one of many documents, a real one of about 50). Each form in turn first; emptied once, then passes= times from memory, the middle of these counts."""
import collections, hashlib, json, os, random, re, statistics as S, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); SMALL = opt.get('small') == 'yes'; LIMIT = opt.get('limit', '30')
PROGRAM_ = {**os.environ, 'PGOPTIONS': '-c jit=off -c default_transaction_isolation=read\\ committed -c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=3 -c standard_conforming_strings=on'}  # as Dispatch opens its connections (store.go)
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-f', '-'], input=text, capture_output=True, text=True, env=PROGRAM_)
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:400].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
if psql('show jit') != 'off': print('PROVES NOTHING: JIT is on, and Dispatch turns it off'); sys.exit(2)
print('JIT IS OFF, as on each connection of Dispatch', flush=True)
q = lambda s: 'null' if s is None else str(s) if isinstance(s, int) else "'" + str(s).replace("'", "''") + "'"
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = 'z_places'
if psql('show debug_io_direct') != 'data' and not SMALL: print('PROVES NOTHING: the reads are not direct, so the machine would keep the pages'); sys.exit(2)
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
CUT = re.compile(r"'2026-11-15T07:01:28\.123456Z'"); FORMS = ('before', 'one'); PRINTED = FORMS; SHARED = ()
SQL = {(f, s): open(os.path.join(HERE, f'repairs-{f}-{s}.sql')).read().strip().rstrip(';') for f in PRINTED for s in ('words-documents', 'alone-held')} | {('before', s): open(os.path.join(HERE, f'repairs-before-{s}.sql')).read().strip().rstrip(';') for s in SHARED}
MAY = re.compile(r"(changed\.created_at <= '2026-11-15T07:01:28\.123456Z'(?:::timestamptz)?) \+ interval '1 hour'"); assert all(len(MAY.findall(SQL['one', s])) >= 1 for s in ('words-documents', 'alone-held')), 'the statement with one repair holds no condition on the changed documents'
for s in ('words-documents', 'alone-held'): SQL['control', s] = MAY.sub(r"\1 - interval '20 days'", SQL['one', s])
SQL |= {(f, 'author-whole'): open(os.path.join(HERE, f'{g}-author-whole.sql')).read().strip().rstrip(';') for f, g in (('before', 'before'), ('one', 'now'))}
NAME = 'artifact_versions_number_time'; psql(f'drop index if exists public.{NAME};')
SEES = psql("select string_agg(key, ',' order by key) from public.projects").replace("'", ''); ROLE = opt.get('role', 'none')
if ROLE != 'none' and psql(f"select has_table_privilege('{ROLE}', 'public.search_text_versions', 'select')") != 't': print(f'PROVES NOTHING: {ROLE} may not read'); sys.exit(2)
print(f"THE ROLE: {ROLE}, its rule on the other kinds' words: {psql('select string_agg(left(coalesce(qual, chr(63)), 40), chr(32)) from pg_policies where tablename = ' + chr(39) + 'search_text_versions' + chr(39) + ' and ' + chr(39) + ROLE + chr(39) + ' = any(roles)')}", flush=True)
rows = json.load(open(sys.argv[1])); rows = rows if isinstance(rows, list) else list(rows.values())[0]; held = {}
for r in rows:
    if r.get('mode') == 'meaning' and r.get('vector') and r.get('kinds', 'all') == 'all' and '-' not in r['query']: held.setdefault(r['query'], r['vector'])
size = int(psql("select vector_dims(embedding) from public.embeddings where embedding is not null limit 1", may=True) or 0) if psql("select to_regclass('public.embeddings')") else 0
texts = sorted(held); random.Random(73772).shuffle(texts); texts = sorted(texts[:int(opt.get('questions', 6))]) or ['wake']; vector = {t: '[' + ','.join(map(str, held[t])) + ']' if t in held else '[' + ','.join(['0.02'] * (size or 1536)) + ']' for t in texts}
newest = psql('select max(created_at) from public.document_search'); most = psql("select project_key from public.document_search where project_key is not null group by 1 order by count(*) desc limit 1")
viewer = psql("select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)"); who = json.dumps({'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True})
identity = psql("select coalesce((select model from public.embeddings limit 1), '')", may=True) if psql("select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'embeddings' and column_name = 'model'") == '1' else opt.get('identity', ''); print(f'VECTORS: {size} numbers each, {"a model is named" if identity else "NO MODEL IS NAMED"}', flush=True)
READ = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local hnsw.ef_search = 400;\nset local hnsw.iterative_scan = relaxed_order;\nset local statement_timeout = '{LIMIT}s';\nselect set_config('dispatch.viewer_sees', '{SEES}', true), set_config('dispatch.viewer_person', 'alice', true), set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_open', 'true', true) \\g /dev/null\nset local role {ROLE};\n"
TYPED = lambda text, n: ', '.join('unknown' if re.search(rf'\${k}(?!\d)', text) else 'text' for k in range(1, n + 1))  # an argument that a statement leaves out has no type of its own
def sent(form, what, x, how=''):
    base = [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60]; own = ['{}', x.get('status', ''), x.get('author', ''), None]
    args = [x['text'], x['project'], 100, x['text'], *own, who, viewer] if what.startswith('words') else base + [vector[x['text']], '0.25', identity] + own + [who, viewer, 'false', x['cut']] if what.startswith('nearest') else base + own + [who, viewer, 'false', x['cut']]
    most_used = max(int(v) for v in re.findall(r'\$(\d+)', SQL[form, what])); args = args[:most_used]; assert len(args) == most_used, (what, most_used, len(args))
    return READ + (f"set local work_mem = '64MB';\n" if what.startswith('words') else '') + f"prepare z_a({TYPED(SQL[form, what], most_used)}) as {CUT.sub(q(x['cut']), SQL[form, what]).replace('777001', str(x.get('n', -1)))};\n{how}execute z_a({', '.join(q(a) for a in args)});\nrollback;\n"
def plan(form, what, x):
    t = psql(sent(form, what, x, 'explain (analyze, buffers, format json) '), may=True); return None if t is None else json.loads(t[t.index('['):])[0]
def answer(form, what, x): a = psql(sent(form, what, x), may=True); return None if a is None else hashlib.sha256(a.encode()).hexdigest()[:16]
ms = lambda v: float(LIMIT) * 1000 if v is None else v['Execution Time'] + v['Planning Time']; read = lambda v: 0 if v is None else v['Plan'].get('Shared Read Blocks', 0); at = lambda v, f: sorted(v)[max(0, -(-int(len(v) * f * 1000) // 1000) - 1)]
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
def looked(v):  # the look-ups of an older version: how many, by which index, pages read from disk below them
    got = [n for n in nodes(v['Plan']) if n.get('Alias') == 'n' and 'Index Scan' in n['Node Type'] and n.get('Relation Name') == 'artifact_versions']; n = max(got, key=lambda m: m['Actual Loops'], default=None)
    return dict(loops=n['Actual Loops'], index=n.get('Index Name'), read=n.get('Shared Read Blocks', 0), ms=n['Actual Total Time'] * n['Actual Loops']) if n else {}
def newer(v): return max((n['Actual Loops'] for n in nodes(v['Plan']) if n.get('Relation Name') == 'artifacts' and n.get('Index Name') == 'artifacts_pkey'), default=0)

AUTHORS = {'an author of many': psql("select created_by->>'id' from public.artifacts where created_by->>'id' <> '' group by 1 order by count(*) desc, 1 limit 1"), 'an author of few': psql("select created_by->>'id' from public.artifacts where created_by->>'id' <> '' group by 1 order by abs(count(*) - 50), 1 limit 1")}
ago = lambda d: f'{d:g} days' if d >= 1 else f'{d * 24:.0f} h'; got = collections.defaultdict(dict); same = collections.Counter(); DAYS = [float(d) for d in opt.get('days', '0.0417,1,7,30').split(',')]; texts = texts[:]; random.Random(1).shuffle(texts)
CUTS = {d: psql(f"select to_char(('{newest}'::timestamptz - interval '{d} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')") for d in DAYS}; n_ = 0
def verdict(last=False):
    done = [k for k in got if len(got[k]) == 2]
    for name_, of_ in (('ALL SEARCHES TOGETHER', done), ('all without an author', [k for k in done if k[0] != 'author-whole']), ('all with an author', [k for k in done if k[0] == 'author-whole'])):
        for c, name in ((0, 'emptied'), (1, 'from memory')):
            if of_: b, a = ([got[k][f][c] for k in of_] for f in FORMS); print(f"DECIDES, {name_}, {name}, {len(of_)} searches: middle {at(b, .5):.0f} to {at(a, .5):.0f} ms ({at(a, .5) / at(b, .5):.2f}), slowest {max(b):.0f} to {max(a):.0f} ({max(a) / max(b):.2f}) | {'KEPT' if at(a, .5) <= 1.15 * at(b, .5) and max(a) <= 1.15 * max(b) else 'BROKEN'}", flush=True)
    for k in done:
        for c, name in ((0, 'emptied'), (1, 'from memory')):
            b, a = (got[k][f][c] for f in FORMS)
            if last and a > 1.15 * b and a > b + 50: print(f"SLOWER, {k[0]}, {k[1]}, {ago(k[2])}, text {k[3]}, {name}: {b:.0f} to {a:.0f} ms", flush=True)
    for what in ('words-documents', 'alone-held', 'author-whole'):
        for who_ in ('every project', 'one project') if what != 'author-whole' else tuple(AUTHORS):
            for days in [None] + (DAYS if last else []):
                keys = [k for k in got if k[0] == what and k[1] == who_ and (days is None or k[2] == days) and len(got[k]) == 2]
                if not keys: continue
                for c, name in ((0, 'emptied'), (1, 'from memory')):
                    b, a = ([got[k][f][c] for k in keys] for f in FORMS); kept = at(a, .5) <= 1.15 * at(b, .5) and max(a) <= 1.15 * max(b)
                    print(f"{'RULE' if days is None else 'BY DAY'}, {what}, {who_}, {'all past times' if days is None else ago(days)}, {name}, {len(keys)} searches: middle {at(b, .5):.0f} to {at(a, .5):.0f} ms ({at(a, .5) / at(b, .5):.2f}), slowest {max(b):.0f} to {max(a):.0f} ({max(a) / max(b):.2f}) | {'KEPT' if kept else 'BROKEN'} | single ones slower by 15 % in {sum(y > 1.15 * x for x, y in zip(b, a))}, faster by 15 % in {sum(y < .85 * x for x, y in zip(b, a))}, the worst {max(y - x for x, y in zip(b, a)):+.0f} ms", flush=True)
for i, t in enumerate(texts):
    for d in DAYS:
        line = []
        for what, who_, more in [(w, p, dict(project=most if p == 'one project' else '')) for w in ('words-documents', 'alone-held') for p in ('every project', 'one project')] + [('author-whole', a, dict(project='', author=AUTHORS[a])) for a in AUTHORS]:
            x = dict(text=t, cut=CUTS[d], **more); n_ += 1
            for form in (FORMS if n_ % 2 else FORMS[::-1]):
                emptied(); c = plan(form, what, x); w = [plan(form, what, x) for _ in range(int(opt.get('passes', 3)))]; got[what, who_, d, i][form] = (ms(c), S.median(ms(v) for v in w)); own = lambda v: [dict(ms=round(n['Actual Total Time'] * n['Actual Loops'], 1), rows=n['Actual Rows'], way=n['Node Type']) for n in nodes(v['Plan']) if n.get('Alias') == 'changed'][:2] if v else None
                out.write(json.dumps(dict(i=i, what=what, who=who_, days=d, form=form, cold=ms(c), warm=[ms(v) for v in w], jit=sum('JIT' in v for v in [c, *w] if v), read=read(c), cut=c is None, lookups=looked(c).get('loops') if c else None, changed=own(w[0]))) + '\n'); out.flush()
            r = [answer(f, what, x) for f in FORMS]; same[r[0] == r[1] and r[0] is not None] += 1; g = got[what, who_, d, i]; line.append(f"{what}, {who_}: {g['before'][0]:.0f} to {g['one'][0]:.0f} / {g['before'][1]:.0f} to {g['one'][1]:.0f}")
        print(f'TEXT {i}, {ago(d)}, ms emptied / from memory, before to after: ' + ' | '.join(line), flush=True)
    print(f'AFTER {i + 1} TEXTS', flush=True); verdict()
print('THE END', flush=True); verdict(True); print(f"ANSWERS: the same in {same[True]} of {sum(same.values())}", flush=True); sys.exit(0 if not same[False] else 1)
