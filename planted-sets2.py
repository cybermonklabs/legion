"""planted-sets.py <list> <folder> db= [questions=4] [days=0.0417,1,9,26] [limit=120]: do the two repairs of a document's older versions give the same answers, compared as SETS. old-repairs3.py compares the raw text of an answer, in which the same rows in another order count as another answer.
The documents' words of a search at a past time: the four parts of the answer (the kept texts with their ranks, the bounds, the documents, and the ids that only count) are each compared as a set, and each difference is named by its part. Then the planted cases: documents whose row is later than their first version, and versions whose times run against their numbers; each is taken back at the end.
CONTROL: the repair, but every changed document is left out. It must answer otherwise wherever a changed document matches; how many match is told beside it."""
import collections, hashlib, json, os, random, re, statistics as S, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); SMALL = opt.get('small') == 'yes'; LIMIT = opt.get('limit', '120')
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-f', '-'], input=text, capture_output=True, text=True)
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:400].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
q = lambda s: 'null' if s is None else str(s) if isinstance(s, int) else "'" + str(s).replace("'", "''") + "'"
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = 'z_places'
if psql('show debug_io_direct') != 'data' and not SMALL: print('PROVES NOTHING: the reads are not direct, so the machine would keep the pages'); sys.exit(2)
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
CUT = re.compile(r"'2026-11-15T07:01:28\.123456Z'"); FORMS = ('before', 'one', 'both') + (('left',) if opt.get('left') == 'yes' else ()); PRINTED = ('before', 'one', 'both'); SHARED = ('words-others', 'nearest-every-0', 'nearest-every-1', 'nearest-one-0', 'nearest-one-1')
SQL = {(f, s): open(os.path.join(HERE, f'repairs-{f}-{s}.sql')).read().strip().rstrip(';') for f in PRINTED for s in ('words-documents', 'alone-held')} | {('before', s): open(os.path.join(HERE, f'repairs-before-{s}.sql')).read().strip().rstrip(';') for s in SHARED}
MAY = re.compile(r"(changed\.created_at <= '2026-11-15T07:01:28\.123456Z'(?:::timestamptz)?) \+ interval '1 hour'"); assert all(len(MAY.findall(SQL['one', s])) >= 1 for s in ('words-documents', 'alone-held')), 'the statement with one repair holds no condition on the changed documents'
for s in ('words-documents', 'alone-held'): SQL['control', s] = MAY.sub(r"\1 - interval '9000 days'", SQL['one', s])
for s in ('words-documents', 'alone-held'):
    a = 'join public.artifacts changed on changed.id = d.artifact_id'; assert SQL['both', s].count(a) == 1, 'the statement joins the changed documents in another way'; SQL['left', s] = SQL['both', s].replace(a, 'join z_places.left_docs l on l.question = 777001 and l.artifact_id = d.artifact_id ' + a)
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
    base = [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60]; own = ['{}', '', '', None]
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
PARTS = ('kept', 'bounds', 'documents', 'others')
def parts(form, x):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\x1f', '-f', '-'], input=sent(form, 'words-documents', x), capture_output=True, text=True)
    if g.returncode and 'statement timeout' in g.stderr: return None
    if g.returncode: print('REFUSED', g.stderr[:300].replace('\n', ' '), flush=True); sys.exit(2)
    a = g.stdout.strip('\n'); v = [json.loads(p) for p in a.split('\x1f')]; assert len(v) == 4, len(v); return dict(zip(PARTS, [sorted(json.dumps(r, sort_keys=True) for r in p) for p in v[:3]] + [sorted((o['kind'], i) for o in v[3] for i in o['ids'].split())])), hashlib.sha256(a.encode()).hexdigest()[:16]
bad = nothing = seen = 0
def compare(name, x, want=None):
    global bad, nothing, seen
    got = {f: parts(f, x) for f in ('before', 'one', 'both', 'control')}
    if got['before'] is None or got['one'] is None or got['both'] is None: nothing += 1; print(f"{name}: NO ANSWER in {LIMIT} s from {[f for f in got if got[f] is None]}", flush=True); return
    b, raw = got['before']; line = []
    for f in ('one', 'both', 'control'):
        v = got[f]; no = ['no answer'] if v is None else [f"{p} ({len(set(map(str, b[p])) - set(map(str, v[0][p])))} gone, {len(set(map(str, v[0][p])) - set(map(str, b[p])))} new)" for p in PARTS if b[p] != v[0][p]]; line.append(f"{f} {'THE SAME' + ('' if v[1] == raw else ', in another order') if not no else 'ANOTHER: ' + ', '.join(no)}"); seen += f == 'control' and bool(no); bad += f != 'control' and bool(no)
    print(f"{name}: kept {len(b['kept'])}, only counted {len(b['others'])}{'' if want is None else ', the planted document is ' + ('there' if want in json.dumps(b['kept']) + str(b['others']) else 'NOT THERE')} | " + ' | '.join(line), flush=True); out.write(json.dumps(dict(name=name, cut=x['cut'], lines=line)) + '\n'); out.flush()
ago = lambda d: f'{d:g} days' if d >= 1 else f'{d * 24:.0f} h'; asked = []
for i, t in enumerate(texts):
    for k, d in enumerate(opt.get('days', '0.0417,1,9,26').split(',')): asked.append(dict(text=t, days=float(d), project=most if (i + k) % 2 else '', cut=psql(f"select to_char(('{newest}'::timestamptz - interval '{d} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")))
late = [r.split('\t') for r in psql("copy (select a.id, v.created_at, w.word from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id and v.number = 1 join public.document_search d on d.artifact_id = a.id cross join lateral (select word from unnest(v.search) u(word, positions, weights) where length(word) between 6 and 20 and word ~ '^[a-z]+$' order by md5(word) limit 1) w where a.kind = 'doc' and v.search is not null and a.created_at < '" + newest + "'::timestamptz - interval '5 days' and d.created_at > v.created_at + interval '2 hours' order by md5(a.id::text) limit 5) to stdout").split('\n') if r]
turned = [r.split('\t') for r in psql("copy (select v.artifact_id, v.number, v.created_at, n.created_at, w.word from public.artifact_versions v join public.artifact_versions n on n.artifact_id = v.artifact_id and n.number = v.number + 1 join public.artifacts a on a.id = v.artifact_id join public.document_search d on d.artifact_id = a.id cross join lateral (select word from unnest(n.search) u(word, positions, weights) where length(word) between 6 and 20 and word ~ '^[a-z]+$' order by md5(word) limit 1) w where a.kind = 'doc' and n.search is not null and v.number > 2 and n.created_at > v.created_at + interval '1 minute' and d.created_at > n.created_at + interval '2 hours' order by md5(v.artifact_id::text || v.number) limit 5) to stdout").split('\n') if r]
turned = list({r[0]: r for r in turned}.values()); undo = []
for d, one_at, _ in late: undo.append(f"update public.artifacts set created_at = '{psql(f'select created_at from public.artifacts where id = {q(d)}')}' where id = '{d}'"); psql(f"begin; set local session_replication_role = replica; update public.artifacts set created_at = '{one_at}'::timestamptz + interval '40 minutes' where id = '{d}'; commit;")
for d, n, a, b, _ in turned: undo += [f"update public.artifact_versions set created_at = '{a}' where artifact_id = '{d}' and number = {n}", f"update public.artifact_versions set created_at = '{b}' where artifact_id = '{d}' and number = {int(n) + 1}"]; psql(f"begin; set local session_replication_role = replica; update public.artifact_versions set created_at = case when number = {n} then '{b}'::timestamptz else '{a}'::timestamptz end where artifact_id = '{d}' and number in ({n}, {int(n) + 1}); commit;")
cut_of = lambda t, more: psql(f"select to_char(('{t}'::timestamptz + interval '{more}') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"); cases = [('late', dict(text=w, project='', cut=cut_of(t, '10 minutes')), d) for d, t, w in late] + [('turned', dict(text=w, project='', cut=cut_of(b, '1 second')), d) for d, n, a, b, w in turned]
try:
    print(psql(f"create index if not exists {NAME} on public.artifact_versions (artifact_id, number, created_at); vacuum analyze public.artifact_versions; select 'THE INDEX: ' || pg_size_pretty(pg_relation_size('public.{NAME}'))"), flush=True)
    for n, (kind, x, d) in enumerate(cases): compare(f'PLANTED {n}, {kind}', x, d)
finally: psql('begin; set local session_replication_role = replica; ' + ''.join(u + '; ' for u in undo) + 'commit;')
for n, x in enumerate(asked): compare(f"SEARCH {n}, {ago(x['days'])}, {'one project' if x['project'] else 'every project'}", x)
psql(f'drop index if exists public.{NAME};')
print(f"THE SAME SETS in every case: {'YES' if not bad else f'NO, {bad} answers differ'}, no answer in {nothing} of {len(cases) + len(asked)} | CONTROL, the changed documents left out: another answer in {seen}", flush=True)
sys.exit(2 if not seen or len(cases) < 6 and not SMALL else 1 if bad else 0)
