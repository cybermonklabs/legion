"""together.py <list> <folder> db= head=<prefix of the new statement's files> [base=c113-] [limit=60] [part=show|rule] [turns=2] [floor=2000]: searches for five or six words that stand together in many documents. Both statements that read documents by words: the search by words alone (documents-list) and the documents' part of the full search (words-documents); without a project and in the largest one.
part=show: for three made questions, one of them with two words in quotes, what PostgreSQL expects and what it finds, how often the rows of words are gathered anew, and the time. part=rule: ten questions (eight made, two with the words of recorded searches), then the architect's rule, then the answers with a control.
Plans are kept without their conditions, so no word of a recorded search leaves."""
import collections, hashlib, json, os, re, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); LIMIT = float(opt.get('limit', '60')); PART = opt.get('part', 'show'); bad = 0
def psql(text, may=False, hide=()):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off'})
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        m = re.search(r'ERROR: +(.{0,160})', g.stderr); t = m[1] if m else g.stderr[:160]
        for h in hide: t = t.replace(h, '…')
        print('PROVES NOTHING: a statement failed:', t if not hide else re.sub(r'"[^"]*"', '"…"', t), flush=True); sys.exit(2)
    return g.stdout.strip()
q = lambda v: 'null' if v is None else str(v) if isinstance(v, int) else "'" + (v if isinstance(v, str) else json.dumps(v)).replace("'", "''") + "'"; print('JIT', psql('show jit'), flush=True)
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'") or 'public'
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
KEEP = ('Node Type', 'Join Type', 'Relation Name', 'Index Name', 'Subplan Name', 'Parent Relationship', 'Strategy', 'Plan Rows', 'Actual Rows', 'Actual Loops', 'Shared Hit Blocks', 'Shared Read Blocks', 'Rows Removed by Join Filter', 'Total Cost')
bare = lambda n: {**{k: n[k] for k in KEEP if k in n}, 'Plans': [bare(c) for c in n.get('Plans', [])]}
SEEN = "'2026-11-15T07:01:28.123456Z'"; AT = psql("select to_char((max(created_at) - interval '10 minutes') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents_made"); TEXT = {}
NEW, BASE = opt['head'], opt.get('base', 'c113-'); FORMS = {'B': ('today' if 'against' not in opt else 'the form before', f'{BASE}base-' if 'against' not in opt else f"{opt['against']}new-"), 'S': ('the new form', f'{NEW}new-')}
for f, (_, head) in FORMS.items():
    for what in ('documents-list', 'words-documents'):
        t = open(os.path.join(HERE, f'{head}{what}.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t, w = re.subn(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
        if SEEN not in t or t.count('z_places.documents_made') < 2 or (w > 0) != (f == 'S' or 'against' in opt): print('PROVES NOTHING: the statement is another:', head, what, w); sys.exit(2)
        TEXT[f, what] = t.replace(SEEN, q(AT))
if any(TEXT['B', w] == TEXT['S', w] for w in ('documents-list', 'words-documents')): print('PROVES NOTHING: both forms are the same'); sys.exit(2)
viewer = json.loads(psql("""select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)""")); who = {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}
big = psql("select a.project_key from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id group by 1 order by count(*) desc, 1 limit 1"); EVERY = int(psql('select count(*) from z_places.documents_made')); W = lambda i, n: [f'zqk{i}x{j}' for j in range(1, n + 1)]
MORE = 'set local enable_mergejoin = off;\nset local enable_hashjoin = off;\n' if opt.get('force') == 'loop' else ''
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local track_io_timing = on;\nset local statement_timeout = '{LIMIT:.0f}s';\n" + MORE; TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'
ARGS = lambda text, project: ', '.join(q(v) for v in (text, project, 100, text, '{}', '', '', None, who, viewer))
def plan(f, what, text, project, how, more=''):
    g = psql(BEGIN + more + f'prepare z_d{TYPES} as {TEXT[f, what]};\nexplain ({how}format json) execute z_d({ARGS(text, project)});\nrollback;\n', may=True, hide=[text]); return None if g is None else json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]
def again(v): return max((n.get('Actual Loops') or 0 for n in nodes(v['Plan']) if n.get('Relation Name') == 'words_filled' or n.get('CTE Name') == 'hits' or (n['Node Type'] == 'Aggregate' and any(x.get('Relation Name') == 'words_filled' for x in nodes(n)))), default=0)  # the most often that a step over the rows of words, or the reading of the hits, ran
def seen(v):  # the documents by the index, and the join of the hits with the gathering of the rows of words
    ns = list(nodes(v['Plan'])); docs = next((n for n in ns if n.get('Relation Name') == 'documents_made' and n['Node Type'] != 'Seq Scan'), None) or next((n for n in ns if n.get('Relation Name') == 'documents_made'), {})
    hit = lambda n: any(c.get('CTE Name') == 'hits' and not (c.get('Subplan Name') or '').startswith('InitPlan') for c in outer(n)); gather = lambda n: next((c for c in outer(n) if c['Node Type'] == 'Aggregate' and any(x.get('Relation Name') == 'words_filled' for x in nodes(c))), None)
    def outer(n):  # a branch without the parts that are worked out apart from it
        yield n
        for c in n.get('Plans', []):
            if c.get('Parent Relationship') not in ('InitPlan', 'SubPlan'): yield from outer(c)
    for n in ns:
        two = [c for c in n.get('Plans', []) if c.get('Parent Relationship') in ('Outer', 'Inner')]
        if len(two) == 2:
            for a, b in (two, two[::-1]):
                g = gather(b)
                if hit(a) and not hit(b) and g: return dict(expected=docs.get('Plan Rows'), found=docs.get('Actual Rows'), gathered=g.get('Actual Loops'), join=f"{n['Node Type']} {n.get('Join Type', '')}", removed=n.get('Rows Removed by Join Filter'), joined=(a.get('Plan Rows'), a.get('Actual Rows')), price=n.get('Total Cost'), start=n.get('Startup Cost'), gives=g.get('Plan Rows'))
    one = [n.get('Actual Loops') for n in ns if n['Node Type'] == 'Aggregate' and any(x.get('Relation Name') == 'words_filled' for x in nodes(n))]
    return dict(expected=docs.get('Plan Rows'), found=docs.get('Actual Rows'), gathered=max((x for x in one if x is not None), default=0), join='no join of hits with words', removed=None, joined=None)
ASK = [('five words, 2 of 100', ' '.join(W(921, 5))), ('six words, 5 of 100, two in quotes', '"{} {}" {} {} {} {}'.format(*W(922, 6))), ('six words, 2 of 100', ' '.join(W(921, 6)))] if PART == 'show' else \
      [(f"{'five' if n == 5 else 'six'} words, {s} of 100", ' '.join(W(i, n))) for i, s in ((921, 2), (922, 5), (923, 10), (924, 20)) for n in (5, 6)]
if PART == 'rule':
    ASK[3] = (ASK[3][0] + ', two in quotes', '"{} {}" {} {} {} {}'.format(*W(922, 6))); ASK[4] = (ASK[4][0] + ', two in quotes', '"{} {}" {} {} {}'.format(*W(923, 5)))
    texts = list(dict.fromkeys(r['query'] for r in json.load(open(sys.argv[1])) if r.get('as_of') and r.get('query') and ' OR ' not in r['query'] and '"' not in r['query'] and ' -' not in ' ' + r['query'])); found = []
    for t in texts:
        if 5 <= int(psql(f"select coalesce(array_length(tsvector_to_array(to_tsvector('english', {q(t)})), 1), 0)", hide=[t])) <= 14:
            w = f"select 1 from z_places.documents_made where search @@ websearch_to_tsquery('english', {q(t)})"; e = json.loads(psql(f'explain (format json) {w}', hide=[t]))[0]['Plan']['Plan Rows']; n = int(psql(f'select count(*) from ({w}) x', hide=[t])); found.append((n / max(1, e), n, e, t))
    found.sort(key=lambda x: (-(x[1] >= 50), -x[0])); print(f'RECORDED SEARCHES with five to fourteen words, no quotes, no OR: {len(found)} of {len(texts)}; those with the most documents beyond what is expected: ' + ', '.join(f'{n} for {e}' for _, n, e, _ in found[:6]), flush=True); ASK += [(f'recorded {k}, {n} documents', t) for k, (_, n, e, t) in enumerate(found[:2], 1)]
if PART == 'margin':
    PROJECTS = [''] + psql(f"select a.project_key from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id group by 1 order by count(*) desc, 1 limit {opt.get('projects', '15')}").split('\n'); ways = collections.defaultdict(list); loops = []
    for i, s in ((921, 2), (922, 5), (923, 10), (924, 20)):
        for n in (1, 2, 3, 4, 5, 6):
            for quotes in ((False, True) if n > 1 else (False,)):
                w = W(i, n); text = ' '.join([f'"{w[0]} {w[1]}"', *w[2:]] if quotes else w)
                for k, project in enumerate(PROJECTS):
                    for kind, what in (('words alone', 'documents-list'), ('full search', 'words-documents')):
                        v = seen(plan('S', what, text, project, '')); u = seen(plan('S', what, text, project, '', 'set local enable_mergejoin = off;\nset local enable_hashjoin = off;\n')); out.write(json.dumps(dict(margin=True, share=s, words=n, quotes=quotes, project=k, kind=kind, way=v, loop=u)) + '\n'); out.flush()
                        ways[kind, n, v['join']].append((v['expected'], round((u['price'] or 0) - (v['price'] or 0), 3), v['price'])); loops += [(kind, s, n, quotes, k)] if v['join'].startswith('Nested') else []
    for (kind, n, join), v in sorted(ways.items()): print(f"MARGIN {kind}, {n} word(s): {join} {len(v)} times | documents expected {min(x[0] for x in v)} to {max(x[0] for x in v)} | the nested loop's price less the price of the way taken: {min(x[1] for x in v)} to {max(x[1] for x in v)}, of prices of {min(x[2] or 0 for x in v):.0f} to {max(x[2] or 0 for x in v):.0f}", flush=True)
    print(f"MARGIN, IN ALL: a nested loop over the rows of words in {len(loops)} of {sum(map(len, ways.values()))} plans | first of them (kind, documents in 100, words, quotes, project by size, 0 = none): {loops[:12]}", flush=True)
    for kind, s, n, quotes, k in sorted(loops, key=lambda x: (-x[1], x[4], x[0]))[:int(opt.get('run', '4'))]:
        w = W({2: 921, 5: 922, 10: 923, 20: 924}[s], n); text = ' '.join([f'"{w[0]} {w[1]}"', *w[2:]] if quotes else w); what = dict((('words alone', 'documents-list'), ('full search', 'words-documents')))[kind]
        for f in 'BS':
            v = plan(f, what, text, PROJECTS[k], 'analyze, buffers, timing off, '); z = v and seen(v); print(f"MARGIN RUN {kind}, {n} words in {s} of 100, {'quotes' if quotes else 'no quotes'}, project {k}, {FORMS[f][0]}: {'stopped' if v is None else round(v['Execution Time'])} ms | {z}", flush=True)
    sys.exit(0)
took = collections.defaultdict(list); cut = collections.Counter(); TURNS = int(opt.get('turns', 1 if PART == 'show' else 2)); PL = (('no project', ''), ('the largest project', big)); WHAT = (('words alone', 'documents-list'), ('full search', 'words-documents'))
print(f'THE PAST TIME {AT} | {EVERY} documents, the largest project {psql("select count(*) from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id where a.project_key = " + q(big))} | the new form: {NEW} | one question at a time, {TURNS} turn(s), stopped after {LIMIT:.0f} s', flush=True)
for turn in range(TURNS):
    for k, (name, text) in enumerate(ASK):
        for place, project in PL:
            for kind, what in WHAT:
                for f in ('SB' if (k + turn) % 2 else 'BS'):
                    key = (name, place, kind, f); told = []; s = None
                    if cut[key]: [took[key + (c,)].append(LIMIT * 1000) for c in (True, False)]; continue  # once stopped, not asked again
                    for cold in (True, False):
                        if cold: emptied()
                        elif cut[key]: took[key + (False,)].append(LIMIT * 1000); told.append('not asked'); continue
                        v = plan(f, what, text, project, 'analyze, buffers, timing off, '); ms = LIMIT * 1000 if v is None else v['Planning Time'] + v['Execution Time']; cut[key] += v is None; took[key + (cold,)].append(ms); told.append('stopped' if v is None else f'{ms:.0f}')
                        many = None if v is None else again(v); v = v or plan(f, what, text, project, ''); s = dict(seen(v), again=many, gives=seen(v).get('gives')); out.write(json.dumps(dict(q=name, place=place, kind=kind, form=f, turn=turn, cold=cold, ms=ms, stopped=bool(cut[key]), seen=s, plan=bare(v['Plan']))) + '\n'); out.flush()
                    if turn == 0: print(f"TOGETHER {name} | {place}, {kind}, {FORMS[f][0]}: ms emptied {told[0]}, from memory {told[1]} | documents expected {s['expected']}, found {'not known' if s['found'] is None else round(s['found'])} | {s['join']}, rows of words gathered {'not known' if s['gathered'] is None else s['gathered']} times, removed by the join {s['removed']} | no step over them or the hits ran more than {'(not known)' if s['again'] is None else s['again']} time(s), rows the gathering expects {s['gives']}", flush=True)
if PART == 'rule':
    at = lambda v, x: sorted(v)[max(0, -(-int(len(v) * x * 1000) // 1000) - 1)]
    for place, _ in PL:
        for kind, _ in WHAT:
            for cold in (True, False):
                b, s = ([sum(took[n, place, kind, f, cold]) / TURNS for n, _ in ASK] for f in 'BS'); ok = at(s, .5) <= 1.15 * at(b, .5) and max(s) <= 1.15 * max(b) and not any(cut[n, place, kind, 'S'] and not cut[n, place, kind, 'B'] for n, _ in ASK); ok or print('THE RULE IS BROKEN, the answers decide how this ends', flush=True)
                print(f"TOGETHER RULE, {place}, {kind}, {'emptied' if cold else 'from memory'}: middle {at(b, .5):.0f} -> {at(s, .5):.0f} ({at(s, .5) / at(b, .5):.2f}), slowest {max(b):.0f} -> {max(s):.0f} ({max(s) / max(b):.2f}) | {'KEPT' if ok else 'BROKEN'} | over 1 s {sum(x > 1000 for x in b)} -> {sum(x > 1000 for x in s)}, over 2.5 s {sum(x > 2500 for x in b)} -> {sum(x > 2500 for x in s)} | slower by 15 % and 50 ms: {', '.join(f'{n} {x:.0f} {y:.0f}' for (n, _), x, y in zip(ASK, b, s) if y > 1.15 * x and y > x + 50) or 'none'}", flush=True)
    def whole(t, text, project): g = psql(BEGIN + f"prepare z_d{TYPES} as select count(*), coalesce(md5(string_agg(x::text, ' ' order by x.r desc, x.created_at desc, x.id)), '') from ({t}\n) x;\nexecute z_d({ARGS(text, project)});\nrollback;\n", may=True, hide=[text]); return None if g is None else tuple(g.split('\t'))
    differ = same = left = 0; quoted = next((n, t) for n, t in ASK if '"' in t)
    for n, t in ASK:
        for place, project in PL:
            a, b = (whole(TEXT[f, 'documents-list'], t, project) for f in 'BS')
            if a is None or b is None: left += 1; print(f'ANSWER {n}, {place}: not compared, one was stopped', flush=True); continue
            differ += a != b; same += a == b; print(f"ANSWER {n}, {place}: {'THE SAME' if a == b else 'ANOTHER'}, rows {a[0]} and {b[0]}", flush=True)
    print(f'ANSWERS: {same} the same, {differ} another, {left} not compared', flush=True)
    c = whole(TEXT['S', 'documents-list'], quoted[1].replace('"', ''), ''); d = whole(TEXT['B', 'documents-list'], quoted[1], ''); print(f"CONTROL, the quotes left out: {'another answer, as it must be' if c != d else 'THE SAME, so the comparison sees nothing'}", flush=True); bad |= bool(differ or left); bad = 2 if c == d else bad
sys.exit(bad if PART == 'rule' else 0)
