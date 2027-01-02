"""table-plans.py <list> <folder> db= head=c113- head2=<newer> [limit=300] [run=yes]: does the newer statement bring the planner back to the word index?
Each question with made words is planned (EXPLAIN alone, nothing runs) with the older printed statement and with the newer one. Printed: which way the first step of `hits` takes to z_places.documents_made, its cost and rows, and whether any other step differs.
run=yes: then c0, c5, c8 run in the newer form without a project, and c0, c5, r1 in both forms in the largest and in a smaller project, memory emptied and as it stands after that."""
import collections, json, os, re, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); LIMIT = opt.get('limit', '300'); HEAD = opt.get('head', 'c113-')
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off'})
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:300].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
q = lambda v: 'null' if v is None else str(v) if isinstance(v, int) else "'" + (v if isinstance(v, str) else json.dumps(v)).replace("'", "''") + "'"; print('JIT', psql('show jit'), flush=True)
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'") or 'public'
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
SEEN = "'2026-11-15T07:01:28.123456Z'"; AT = psql("select to_char((max(created_at) - interval '10 minutes') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents_made"); OLD = "to_tsvector('english', v.number::text)::text else '' end"; NEW = '(select count(*) from generate_series(1, v.number)) else 0 end'; TEXT = {}
for key, head in (('as printed', HEAD), ('new price', opt['head2'])):
    t = open(os.path.join(HERE, f'{head}new-words-documents.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t = re.sub(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
    if SEEN not in t: print('REFUSED the statement is another'); sys.exit(2)
    TEXT['new', key] = t.replace(SEEN, q(AT))
if TEXT['new', 'as printed'] == TEXT['new', 'new price']: print('REFUSED both statements are the same'); sys.exit(2)
viewer = psql("""select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)"""); who = {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}
big, small = (psql(f"select a.project_key from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id group by 1 order by count(*) {o}, 1 offset {n} limit 1") for o, n in (('desc', 0), ('desc', 8)))
near_ = lambda k: psql(f"select a.project_key from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id group by 1 order by abs(count(*) - {k}), 1 limit 1")
PLACES = [(f'the project nearest to {k} documents', near_(k)) for k in map(int, opt.get('sizes', '40,200,600').split(','))]
c = lambda n: f'zqk{900 + n}x1'; ASK = [(f'c{k}', x) for k, x in enumerate([c(1), c(2), c(3), c(4)] + [f'{c(a)} OR {c(b)}' for a, b in ((1, 2), (2, 3), (3, 4), (1, 4))] + [f'{c(1)} {c(2)}', f'{c(3)} {c(4)}'])] + [(f'g{k}', x) for k, x in enumerate(('zqk29x1', 'zqk901x1 zqk902x1 zqk29x1', 'zqk903x1 zqk13x2', 'zqk904x1 zqk57x2 zqk57x3', 'zqk29x1 OR zqk57x1'), 1)] + [('r1', c(5)), ('r2', f'{c(1)} {c(5)}'), ('o1', f'{c(1)} OR {c(2)} OR {c(3)} OR {c(4)}'), ('ph', f'"{c(1)} {c(2)}"'), ('x1', f'-{c(5)}'), ('m1', f'{c(1)} OR {c(2)} OR {c(5)}')]
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local track_io_timing = on;\nset local statement_timeout = '{LIMIT}s';\n"
def plan(side, price, words, project, how='format json', more=''):
    g = psql(BEGIN + more + 'prepare z_d(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb) as ' + TEXT[side, price] + f";\nexplain ({how}) execute z_d({', '.join(q(v) for v in (words, project, 100, words, '{}', '', '', None, who, viewer))});\nrollback;\n", may=True); return None if g is None else json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]
def first(v):  # the reading of the documents inside hits
    hits = next((n for k in ('CTE hits', 'CTE document_matched') for n in nodes(v['Plan']) if n.get('Subplan Name') == k), v['Plan']); return next((n for n in nodes(hits) if n.get('Relation Name') == 'documents_made'), {})
def way(n): return n.get('Node Type', '?') + ' ' + (n.get('Index Name') or ' '.join(c.get('Index Name', '') for c in nodes(n) if c.get('Index Name')))
shape = lambda n: (n['Node Type'], n.get('Join Type'), n.get('Relation Name'), n.get('Index Name'), n.get('Parent Relationship'), tuple(shape(c) for c in n.get('Plans', []) if not (n.get('Relation Name') == 'documents_made' and any(x.get('Function Name') == 'generate_series' for x in nodes(c)))))
found = collections.Counter(); print(f'THE PAST TIME {AT} | the statements of {HEAD}', flush=True)
for side in ('new',):
    for place, project in PLACES:
        for n, words in ASK:
            if project and n not in ('c0', 'c5', 'c8', 'g1', 'r1', 'm1'): continue
            a, b = (plan(side, k, words, project) for k in ('as printed', 'new price')); x, y = first(a), first(b); index = lambda n: n.get('Node Type') == 'Bitmap Heap Scan'; found[side, place, 'as printed', index(x)] += 1; found[side, place, 'new price', index(y)] += 1
            f = None if index(y) or project else plan(side, 'new price', words, project, more='set local enable_seqscan = off;\nset local enable_indexscan = off;\n'); z = first(f) if f else {}
            out.write(json.dumps(dict(side=side, place=place, n=n, printed=a, new=b, forced=f)) + '\n'); print(f"PRICE, {side}, {place}, {n}: {way(x)} (cost {x.get('Total Cost')}, rows {x.get('Plan Rows')}) -> {way(y)} (cost {y.get('Total Cost')}, rows {y.get('Plan Rows')}) | whole plan {a['Plan']['Total Cost']:.0f} -> {b['Plan']['Total Cost']:.0f}, its shape {'the same' if shape(a['Plan']) == shape(b['Plan']) else 'another'}" + (f" | the word index forced in the newer form: {way(z)} cost {z.get('Total Cost')}, whole plan {f['Plan']['Total Cost']:.0f}" if f else ''), flush=True)
for side in ('new',):
    for place, _ in PLACES: print(f"PRICE, IN ALL, {side}, {place}: through the word index {found[side, place, 'as printed', True]} of {sum(found[side, place, 'as printed', k] for k in (True, False))} as printed, {found[side, place, 'new price', True]} in the newer form", flush=True)
if opt.get('run') == 'yes':
    for place, project in PLACES: print(f"DOCUMENTS of {place}: {psql('select count(*) from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id where a.project_key = ' + q(project)).strip()}", flush=True)
    for place, project, asked in [(a, b, ('c0', 'c5', 'c8', 'g1', 'r1', 'm1')) for a, b in PLACES]:
        for n, words in ASK:
            if n not in asked: continue
            for form in (('new price', 'as printed') if project else ('new price',)):
                told = []
                for cold in (True, False):
                    if cold: emptied()
                    v = plan('new', form, words, project, 'analyze, buffers, timing off, format json'); out.write(json.dumps(dict(run=n, place=place, form=form, cold=cold, plan=v)) + '\n'); out.flush(); told.append(v)
                told += [None] * (2 - len(told))
                s_ = first(told[0]) if told[0] else {}; print(f"RUN, {place}, {n}, {'the newer form' if form == 'new price' else 'the older form'}: emptied {told[0] and round(told[0]['Execution Time'])}, from memory {told[1] and round(told[1]['Execution Time'])} ms | planning {told[1] and round(told[1]['Planning Time'])} | blocks from disk {told[0] and told[0]['Plan']['Shared Read Blocks']}, in all {told[1] and told[1]['Plan']['Shared Hit Blocks'] + told[1]['Plan']['Shared Read Blocks']} | first step {way(s_)}, rows {s_.get('Actual Rows')}, loops {s_.get('Actual Loops')}", flush=True)
