"""pairs-mended.py <replay.json> <out dir> db=<database> sql=one-word-statement.sql do=answers|time|parts [cost=10000] [form=blind|apart]: the search through the index of neighbouring words (pairs.sql) once more, mended where pairs-answers.py showed that the server works out the pairs of each text while it searches.
blind: the words of a side reach the server as a value that it does not know while it plans. With words that its statistics do not hold it expects one text, finds thousands, and then sees no use in the index of pairs. Also the function carries a true cost. apart: besides, each side of an OR has a reading of its own.
answers: as pairs-answers.py, with the mended form in place of the first one. time: today's form and the mended one; then the mended one for issues alone and for the other kinds alone. parts: for numbers=109,35,111 what the time of a text that is left consists of, step by step.
No word is printed."""
import collections, concurrent.futures as cf, json, os, re, statistics as S, subprocess, sys, threading, time, urllib.parse as U
opt = dict(x.split('=', 1) for x in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); rows = json.load(open(sys.argv[1])); MARK = '2026-12-31T12:00:00.000000Z'; LIMIT = int(opt.get('limit', 60))
dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']; STATEMENT = open(os.path.join(HERE, opt['sql'])).read(); T = 'public.search_text_versions'
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def run(sql):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=sqlstate'], input=sql, capture_output=True, text=True, timeout=7000); return got.stdout, (re.search(r'ERROR:\s+(\w{5})', got.stderr) or [0, None])[1], got.returncode
def sure(sql):
    text, code, c = run(sql)
    if c: stop(f'the database refuses with {code}')
    return [l.split('\t') for l in text.splitlines() if l]
lit = lambda v: "'" + v.replace("'", "''") + "'"; source = open(os.path.join(HERE, 'phrase-count.py')).read(); exec(source[source.index('TOKEN = '):source.index('quoted = [')])
WORDS = "v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery"; KIND1, KIND2 = WORDS + ' and true', "(select querytree(q.tsq) from q) = 'T' and true"
if STATEMENT.count(MARK) != 4 or STATEMENT.count(KIND1) != 1 or STATEMENT.count(KIND2) != 1: stop('the statement has another form')
TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'; AUTHOR = lit(json.dumps(dict(kind='person', id='alice'))); VIEW = lambda **k: lit(json.dumps({**dict(all=True, open=True, private=False, sees=[], person='alice', session='', own_sign_in=False, lists=[], issued=[]), **k}))
if not sure("select to_regclass('public.z_pairs_all')")[0][0]: stop('the index of pairs is not here')
SET = f"begin transaction isolation level repeatable read, read only; set local jit = off; set local plan_cache_mode = force_custom_plan; set local work_mem = '64MB'; set local statement_timeout = '{LIMIT}s';\n"
unquote = lambda x: re.sub(r"(?s)^'(.*)'(:[*A-D]+)?$", r'\1', x).replace("''", "'"); ALL = ['comment', 'issue', 'ask', 'message']; seen = {}
def sides(query):
    if query not in seen:
        tsq = sure(f"prepare z_q{TYPES} as {STATEMENT[:STATEMENT.index('text_versions as not materialized')].rstrip().rstrip(',')} select tsq::text from q;\nexecute z_q({lit(query)}, '', 1, '', '{{}}', '', '', null, null, null);")[0][0]; got = split(tsq)
        if got is None or not all(w for w, _ in got) or not any(p for _, p in got): seen[query] = None
        else: seen[query] = [(' & '.join(w), [int(sure(f'select z_places.pair_number({lit(unquote(a))}, {lit(unquote(b))})')[0][0]) for a, b in p]) for w, p in got]
    return seen[query]
def condition(got, kinds, form):
    f = 'word_pairs_less' if form == 'less' else 'word_pairs'; one = f'z_places.{f}(v.match_search, v.kind)'; out = []
    for w, numbers in got:
        near = f"{one} @> '{{{','.join(map(str, sorted(set(numbers))))}}}'::integer[]"; near = near if form == 'bare' or 'issue' not in kinds else f"({near} or {one} @> '{{-1}}'::integer[])"; ask = f'(select {lit(w)}::tsquery)' if form == 'blind' and len(numbers) else f'{lit(w)}::tsquery'; out.append(f"(v.match_search @@ {ask} and {near})" if numbers else f"v.match_search @@ {lit(w)}::tsquery")
    return '(' + ' or '.join(out) + ')'
def raw(text):  # each side of the query's ORs as the server wrote it, with what it leaves out
    t, at = [], 0
    while at < len(text.rstrip()): m = TOKEN.match(text, at); t.append(m[1]); at = m.end()
    out, deep = [[]], 0
    for x in t:
        deep += (x == '(') - (x == ')')
        if x == '|' and not deep: out.append([])
        else: out[-1].append(x)
    return [' '.join(x) for x in out]
TEXTS = {}
def parsed(query):
    if query not in TEXTS: TEXTS[query] = sure(f"prepare z_q{TYPES} as {STATEMENT[:STATEMENT.index('text_versions as not materialized')].rstrip().rstrip(',')} select tsq::text from q;\nexecute z_q({lit(query)}, '', 1, '', '{{}}', '', '', null, null, null);")[0][0]
    return TEXTS[query]
INNER = "    from (select v.kind, v.id, v.issue_key, v.project_key, v.search from text_versions v, q\n           where (select querytree(q.tsq) from q) <> 'T' and " + KIND1
if STATEMENT.count(INNER) != 1: stop('the words stand elsewhere')
SENT_ = []
def sent_(text):  # each constant of the condition becomes a parameter after the statement's own ten
    SENT_.clear()
    def one_(m):
        if m[0].startswith("'{-1}'"): return m[0]
        SENT_.append((('integer[]', m[0]) if m[0].endswith('[]') else ('text', m[0][:-len('::tsquery')]))); return f'${10 + len(SENT_)}' + ('' if m[0].endswith('[]') else '::tsquery')
    return re.sub(r"'(?:[^']|'')*'::(?:tsquery|integer\[\])", one_, text)
BEGUN = "v.started_at <= '2026-12-31T12:00:00.000000Z'::timestamptz"
if STATEMENT.count(BEGUN) != 1: stop('the past time is tested elsewhere')
def statement(form, query, kinds, at):
    if form.endswith(('-both', '-start')):  # the time at which a text began is tested on the row: the index by kind, item and beginning cannot serve it, and its share is guessed as before
        return statement(form.replace('-both', '-kept').replace('-start', ''), query, kinds, at).replace(BEGUN.replace(MARK, at), '(' + BEGUN.replace(MARK, at) + ') is true')
    kept = form.endswith('-kept'); form = form.removesuffix('-kept'); k = ' and v.kind = any(array[' + ','.join(map(lit, kinds)) + '])'
    if kept: k = ' and (v.kind = any(array[' + ','.join(map(lit, kinds)) + '])) is true'  # no index by kind can serve it, and its share is guessed as before
    if form == 'today': return STATEMENT.replace(KIND1, WORDS + k).replace(KIND2, KIND2[:-9] + k).replace(MARK, at)
    if form == 'sent':
        cond_ = sent_(condition(sides(query), kinds, 'pairs'))
        if kept: SENT_.append(('text[]', 'array[' + ','.join(map(lit, kinds)) + ']::text[]')); k = f' and (v.kind = any(${10 + len(SENT_)})) is true'
        return STATEMENT.replace(KIND1, cond_ + k).replace(KIND2, KIND2[:-9] + k).replace(MARK, at)
    if form != 'apart': return STATEMENT.replace(KIND1, condition(sides(query), kinds, form) + k).replace(KIND2, KIND2[:-9] + k).replace(MARK, at)
    i = STATEMENT.index(INNER); j = STATEMENT.index('          offset 0) v, q\n   where v.search @@ q.tsq\n', i); rest = STATEMENT[i + len(INNER):j]; exact = raw(parsed(query)); got = sides(query); parts = []
    if len(exact) != len(got): stop('the sides do not agree')
    for n, side in enumerate(got):  # a reading for each side, and a text goes with the first side that it matches
        before = ' or '.join(f'v.search @@ {lit(x)}::tsquery' for x in exact[:n])
        parts.append(f"select v.* from (select v.kind, v.id, v.issue_key, v.project_key, v.search from text_versions v, q\n           where {condition([side], kinds, 'blind')}{k}{rest} offset 0) v where v.search @@ {lit(exact[n])}::tsquery" + (f' and not ({before})' if before else ''))
    whole_ = STATEMENT[:i] + '    from (' + '\n union all '.join(parts) + ') v, q\n' + STATEMENT[j + len('          offset 0) v, q\n   where v.search @@ q.tsq\n'):]
    return whole_.replace(KIND2, KIND2[:-9] + k).replace(MARK, at)
call = lambda query, project, viewer: f"execute z_w({lit(query)}, {lit(project)}, 100, {lit(query)}, '{{}}', '', '', null, {AUTHOR}, {viewer})"
def answer(form, query, project, kinds, at, viewer):
    whole = statement(form, query, kinds, at); cut = whole.index('text_standing as materialized (')
    text, code, c = run(SET + f"prepare z_w{TYPES} as {whole};\n{call(query, project, viewer)};\nprepare z_m{TYPES} as {whole[:cut].rstrip().rstrip(',')} select count(*), md5(string_agg(m.kind || ' ' || m.id || ' ' || m.r::text, ',' order by m.kind, m.id)) from text_matched m;\n{call(query, project, viewer).replace('z_w', 'z_m')};\nrollback;\n")
    if c: return None, code
    *first, last = text.rstrip('\n').split('\n'); whole_ = '\n'.join(first).split('\t')
    for i in (0, 1, 3): whole_[i] = json.dumps(sorted(json.loads(whole_[i]), key=lambda x: json.dumps(x, sort_keys=True)) if i < 3 else sorted([x['kind'], sorted(x['ids'].split())] for x in json.loads(whole_[i])), sort_keys=True)
    return (whole_, last), int(last.split('\t')[0])
COST = int(opt.get('cost', 10000)); FORM = opt.get('form', 'blind'); sure(f'alter function z_places.word_pairs(tsvector, text) cost {COST}'); print('THE COST given to the function:', sure("select procost from pg_proc where oid = 'z_places.word_pairs(tsvector, text)'::regprocedure")[0][0], flush=True)
newest = max(r['as_of'] for r in rows if r.get('as_of')); quoted = [dict(name=str(r['n']), query=r['query'], kinds=ALL if r['kinds'] == 'all' else r['kinds'].split(','), project=dict(U.parse_qsl(U.urlsplit(r['target']).query)).get('project', ''), at=r['as_of']) for r in rows if '"' in r['query'] and r.get('as_of') and len(re.findall(r'\w+', r['query'])) < 100]
quoted = quoted[:int(opt.get('most', len(quoted)))]; served = [r for r in quoted if r['kinds'] != ['issue'] and sides(r['query'])]; print(f'PHRASES: {len(quoted)} recorded ones, {len(served)} of them through the pairs; the others stay with today\'s form: issues alone, a side without a word, or no two neighbours', flush=True)
keep = open(os.path.join(sys.argv[2], 'near.jsonl'), 'a'); bad = []
if opt['do'] == 'answers':
    PLANT = {'places': ('comment', "string_agg(case when i % 3 = 0 then 'zqfar zqnear' when i % 3 = 1 then 'zqnear zqmid' else 'zqmid zqend' end, ' ') from generate_series(1, 900) i"), 'high': ('message', "string_agg('zqf' || i, ' ') || ' zqhigh zqhigher' from generate_series(1, 16500) i"), 'edge': ('message', "string_agg('zqg' || i, ' ') || ' zqedge zqedger zqedgest' from generate_series(1, 16381) i"), 'twice': ('ask', "'zqtwin zqtwin zqlone'")}
    out_ = f"delete from {T} where event_id > 9000000000000;"; sure(out_ + ''.join(f"insert into {T} (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search) select '{k}', '00000000-7377-4000-8000-0000000000{i:02d}', null, '', {9000000000001 + i}, 1, '2020-01-01', '', 'row', to_tsvector('english', (select {text}));\n" for i, (k, text) in enumerate(PLANT.values())))
    cases = [(n, f'"{q}"', ALL) for n, q in (('places', 'zqnear zqmid'), ('places', 'zqfar zqmid'), ('high', 'zqhigh zqhigher'), ('high', 'zqf16382 zqf16383'), ('edge', 'zqedge zqedger'), ('edge', 'zqedger zqedgest'), ('twice', 'zqtwin zqtwin'), ('twice', 'zqtwin zqlone'))]
    when = {name: sure(f"select to_char((timestamptz {lit(newest)} - interval '{gap}') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")[0][0] for name, gap in (('15 minutes', '15 minutes'), ('1 day', '1 day'), ('30 days', '30 days'), ('180 days', '180 days'))}
    size = float(sure(f"select reltuples from pg_class where oid = '{T}'::regclass")[0][0]); share = min(100.0, 100 * 12000 / max(size, 1)); STANDS = f"v.started_at <= {lit(when['1 day'])}::timestamptz and v.ended_at > {lit(when['1 day'])}::timestamptz"; PLAIN = lambda c: f"{c} ~ '^[a-z]{{4,14}}$' and to_tsquery('english', {c})::text = quote_literal({c})"
    near = sure(f"""with t as materialized (select v.id, v.project_key, v.search from {T} v tablesample system ({share}) repeatable (7377) where v.kind = 'comment' and {STANDS} order by md5(v.id) limit 200), w as materialized (select t.id, t.project_key, u.lexeme, p.at from t cross join lateral unnest(t.search) u cross join lateral unnest(u.positions) p(at) where {PLAIN('u.lexeme')})
 select * from (select distinct on (a.id) a.lexeme, b.lexeme, a.project_key from w a join w b on b.id = a.id and b.at = a.at + 1 and b.lexeme <> a.lexeme order by a.id, md5(a.at::text)) x order by md5(x::text) limit {int(opt.get('cases', 10))}"""); PROJECT = collections.Counter(p for _, _, p in near).most_common(1)[0][0]
    for i, (a, b, _) in enumerate(near): c, d, _ = near[(i + 1) % len(near)]; cases += [('neighbours', f'"{a} {b}"', ALL), ('neighbours, comments alone', f'"{a} {b}"', ['comment']), ('with OR', f'"{a} {b}" OR "{c} {d}"', ALL), ('OR and one word', f'"{a} {b}" OR {d}', ALL), ('beside an excluded phrase', f'"{a} {b}" -"{c} {d}"', ALL), ('beside a word', f'"{a} {b}" {c}', ALL)]
    HEAD = STATEMENT[:STATEMENT.index('status_comment_versions as materialized (')].rstrip().rstrip(',').replace(MARK, when['30 days'])
    across = sure(SET.replace(f"'{LIMIT}s'", "'600s'") + f"""prepare z_a{TYPES} as {HEAD}, i as materialized (select v.id, v.event_seq from {T} v tablesample system ({min(100.0, share * 6)}) repeatable (7377) where v.kind = 'issue' and v.spec_version is not null and v.ended_at < 'infinity' and v.started_at <= '{when['30 days']}'::timestamptz and v.ended_at > '{when['30 days']}'::timestamptz limit 60),
 w as materialized (select v.id, u.lexeme, p.at, p.weight from text_versions v join i on i.id = v.id and i.event_seq = v.event_seq and v.kind = 'issue' cross join lateral unnest(v.search) u cross join lateral unnest(u.positions, u.weights) p(at, weight)), e as (select id, min(at) filter (where weight = 'C') as first from w group by id)
 select a.lexeme, b.lexeme from e join w a on a.id = e.id and a.at = e.first - 1 and a.weight <> 'C' join w b on b.id = e.id and b.at = e.first where {PLAIN('a.lexeme')} and {PLAIN('b.lexeme')} limit 3;
execute z_a('x', '', 1, '', '{{}}', '', '', null, null, {VIEW()});\nrollback;"""); cases += [('title and spec', f'"{a} {b}"', ALL) for a, b in across]
    print(f'CASES: {len(cases)} queries at {len(when)} times, with a project and without; {len(across)} across a title and a spec', flush=True)
    asked = [(r['name'], r['query'], r['project'], r['kinds'], r['at'], 'recorded') for r in served] + [(f'{n}, {w}', q, p, k, t, n) for n, q, k in cases for w, t in when.items() for p in ('', PROJECT)]; tally = collections.defaultdict(lambda: [0, 0, 0, 0]); SOME = VIEW(all=False, open=False, private=True, sees=[PROJECT])
    jobs = [(x, who, viewer) for x in asked for who, viewer in ((('all', VIEW()), ('some', SOME)) if x[5] != 'recorded' else (('all', VIEW()),))]; [sides(q) for _, q, _ in cases]
    both = lambda j: (answer('today', *j[0][1:5], j[2]), answer(FORM, *j[0][1:5], j[2])); t0 = time.monotonic()
    with cf.ThreadPoolExecutor(int(opt.get('beside', 8))) as pool:
        for ((name, query, project, kinds, at, group), who, _), ((a, n), (b, m)) in zip(jobs, pool.map(both, jobs)):
            x = tally[group]; x[0] += 1
            if a is None or b is None: x[3] += 1; print(f'NO ANSWER {name}: today {n if a is None else "ok"}, pairs {m if b is None else "ok"}'); continue
            x[1] += a == b; x[2] += n > 0; keep.write(json.dumps(dict(do='answers', name=name, project=bool(project), who=who, same=a == b, rows=n)) + '\n'); keep.flush()
            if a != b: bad.append(name); print(f'DIFFERS {name}, {"one project" if project else "no project"}, reader {who}: today {n} texts, pairs {m}', flush=True)
    print(f'{len(jobs)} searches asked in both forms in {time.monotonic() - t0:.0f} s', flush=True)
    for g, x in tally.items(): print(f'ANSWERS, {g}: the same in {x[1]} of {x[0]}, {x[2]} of them with a text, {x[3]} without an answer')
    left_out = sure(f"""with t as materialized (select v.id, v.search from {T} v tablesample system ({share}) repeatable (7377) where v.kind = 'comment' and {STANDS} order by md5(v.id) limit 400), w as materialized (select t.id, u.lexeme, p.at from t cross join lateral unnest(t.search) u cross join lateral unnest(u.positions) p(at) where {PLAIN('u.lexeme')})
 select * from (select distinct on (a.id) a.lexeme, b.lexeme from w a join w b on b.id = a.id and b.at = a.at + 1 and b.lexeme <> a.lexeme where z_places.pair_number(a.lexeme, b.lexeme) % 10 = 0 order by a.id, md5(a.at::text)) x order by md5(x::text) limit 12"""); LEFT = [('a pair that is left out', f'"{a} {b}"', ['comment']) for a, b in left_out]
    for name, form in (('without the number -1', 'bare'), ('with every tenth pair left out', 'less')):
        d = tried = 0
        for n, query, kinds in cases if form == 'bare' else LEFT:
            got = sides(query)
            if not got or (form == 'less' and not any(v % 10 == 0 for _, p in got for v in p)) or (form == 'bare' and 'issue' not in kinds) or tried >= 12: continue
            a, b = answer('today', query, '', kinds, when['30 days' if n == 'title and spec' else '1 day'], VIEW())[0], answer(form, query, '', kinds, when['30 days' if n == 'title and spec' else '1 day'], VIEW())[0]; tried += 1; d += a is not None and b is not None and a != b
        print(f'CONTROL {name}: {d} of {tried} answers differ', flush=True); bad += [] if d else ['!' + name]
    sure(out_ + f' vacuum {T};')
    if any(b[0] == '!' for b in bad): stop('a control found nothing')
    sys.exit(1 if bad else 0)
shapes_ = {}; differs_ = []; ms_ = {}; nodes_out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'a')
if opt['do'] == 'plans':  # each part of the plan that reads, from emptied memory: numbers only, no word
    evict_ = sure("select p.oid::regproc from pg_proc p where p.proname = 'pg_buffercache_evict_all'")[0][0]; total = {}
    def walk(x, loops=1):
        kids = x.get('Plans', []); own = {k: x.get(k, 0) - sum(c.get(k, 0) for c in kids) for k in ('Shared Read Blocks', 'Shared Hit Blocks', 'Shared I/O Read Time')}
        yield x, own
        for c in kids: yield from walk(c)
    PARTS_ = {'all its kinds': ALL, 'issues alone': ['issue'], 'the others alone': ['comment', 'ask', 'message']}
    if opt.get('rare') == 'yes':  # how many texts hold all the words of a side before the phrase is tested: few of them, and today's way has little to read
        for r in served:
            words_ = [' & '.join([w]) for w, n in sides(r['query'])]; cells = []
            for part, ks in PARTS_.items():
                ks = [k for k in r['kinds'] if k in ks]
                if ks and part != 'all its kinds': cells.append(part + ' ' + f"{int(sure(f'select count(*) from {T} v where (' + ' or '.join(f'v.search @@ {lit(w)}::tsquery' for w in words_) + ') and v.kind = any(array[' + ','.join(map(lit, ks)) + '])')[0][0]):,}")
            print(f"RARE {r['name']}: versions with every word of a side: " + ', '.join(cells), flush=True)
    for name, part_, kinds_ in [(n, p_, k_) for n in opt['numbers'].split(',') for p_, k_ in PARTS_.items()]:
        r = next(r for r in served if r['name'] == name); r = dict(r, kinds=[k for k in r['kinds'] if k in kinds_])
        if not r['kinds'] or (part_ != 'all its kinds' and len(r['kinds']) == len(next(x for x in served if x['name'] == name)['kinds'])): continue
        for form in opt.get('forms', 'today,blind,pairs').split(','):
            SENT_.clear(); asked_ = statement(form, r['query'], r['kinds'], r['at']); types_ = TYPES[:-1] + ''.join(', ' + t for t, _ in SENT_) + ')'; asks_ = call(r['query'], r['project'], VIEW()).rstrip(); asks_ = asks_[:-1] + ''.join(', ' + v for _, v in SENT_) + ')'
            if form.startswith('sent') != bool(SENT_): stop('the words are not sent apart')
            sure(f'select * from {evict_}()'); text, code, c = run(SET + f"prepare z_w{types_} as {asked_};\nexplain (analyze, buffers, format json) {asks_};\nrollback;\n")
            if c: print(f'PLAN {name}, {form}, {part_}: cut, {code}', flush=True); continue
            plan = json.loads(text[text.index('['):])[0]; top = plan['Plan']; print(f"PLAN {name}, {form}, {part_}, alone, emptied: {plan['Planning Time'] + plan['Execution Time']:,.0f} ms, blocks {top['Shared Read Blocks'] + top['Shared Hit Blocks']:,}, from disk {top['Shared Read Blocks']:,}", flush=True)
            shape_ = [(x['Node Type'], x.get('Index Name'), x.get('Relation Name'), x.get('Join Type')) for x, _ in walk(top)]; shapes_[name, part_, form] = (shape_, [round(x['Plan Rows']) for x, _ in walk(top)], top['Shared Read Blocks'] + top['Shared Hit Blocks'])
            if form.startswith('sent') and (name, part_, form.replace('sent', 'pairs')) in shapes_: w_ = shapes_[name, part_, form.replace('sent', 'pairs')]; n_ = shapes_[name, part_, form]; print(f"   SENT AS PARAMETERS, {len(SENT_)} of them: the plan is {'THE SAME' if w_[0] == n_[0] else 'ANOTHER'}, the planned rows {'the same' if w_[1] == n_[1] else 'others'}, blocks {n_[2]:,} for {w_[2]:,}", flush=True); differs_ += [(name, part_)] if w_[0] != n_[0] else []
            sort_ = collections.Counter()
            for x, own in walk(top): sort_['the word index' if x.get('Index Name') == 'search_text_versions_search' else 'the pair index' if 'pairs' in x.get('Index Name', '') else 'the rows' if x.get('Relation Name') == 'search_text_versions' else 'the rest'] += own['Shared Read Blocks']
            print('   FROM DISK: ' + ', '.join(f'{k} {sort_[k]:,}' for k in ('the word index', 'the pair index', 'the rows', 'the rest')), flush=True)
            ms_[name, part_, form] = plan['Planning Time'] + plan['Execution Time']
            for x, own in walk(top):
                if x.get('Index Name', '').startswith(('search_text_versions_', 'z_pairs')) and x['Shared Read Blocks'] + x['Shared Hit Blocks'] > 100: cond_ = str(x.get('Index Cond', '')); print(f"   INDEX {x['Index Name']} by {x['Node Type']}, asked by {' '.join(w for w in ('kind', 'started_at', 'event_seq', ' id', '@@', '@>') if w in cond_) or 'nothing'}: planned {x['Plan Rows']:,}, found {x['Actual Rows']:,.0f} x {x['Actual Loops']:,}, blocks {x['Shared Read Blocks'] + x['Shared Hit Blocks']:,}, from disk {x['Shared Read Blocks']:,}, cost {x['Total Cost']:,.0f}", flush=True)
                if x['Node Type'] == 'BitmapAnd': print(f"   BOTH INDEXES TOGETHER (BitmapAnd): planned {x['Plan Rows']:,}, cost {x['Total Cost']:,.0f}", flush=True)
            def above(x, up=()):  # the steps that open a text, each with the three steps over it: how many it opens, how many are left after each test
                yield x, up
                for c in x.get('Plans', []): yield from above(c, (x,) + up)
            n_ = lambda y: dict(step=y['Node Type'], index=y.get('Index Name'), table=y.get('Relation Name'), under=y.get('Subplan Name'), loops=y['Actual Loops'], rows=y['Actual Rows'], planned=y['Plan Rows'], check=y.get('Rows Removed by Index Recheck', 0), filtered=y.get('Rows Removed by Filter', 0), joined=y.get('Rows Removed by Join Filter', 0), disk=y['Shared Read Blocks'], hit=y['Shared Hit Blocks'], io=round(y.get('Shared I/O Read Time', 0), 1), ms=round(y['Actual Total Time'] * y['Actual Loops'], 1), planned_helpers=y.get('Workers Planned', 0))
            nodes_out.write(json.dumps(dict(number=name, form=form, part=part_, ms=plan['Planning Time'] + plan['Execution Time'], nodes=[n_(x) for x, _ in walk(top)])) + '\n'); nodes_out.flush()
            for x, up in above(top):
                if x.get('Relation Name') != 'search_text_versions': continue
                a = n_(x); opened = a['loops'] * (a['rows'] + a['check'] + a['filtered'])
                if opened < 200: continue
                print(f"   OPENED by {a['step']} {a['index'] or ''}: {opened:,.0f} texts, planned {a['planned']:,}, left {a['loops'] * a['rows']:,.0f}, thrown away by the check {a['loops'] * a['check']:,.0f}, by the rest {a['loops'] * a['filtered']:,.0f} | {a['ms']:,.0f} ms, pages {a['disk'] + a['hit']:,}, from disk {a['disk']:,} | over it: " + '; '.join(f"{b['step']}{' ' + b['under'] if b['under'] else ''} leaves {b['loops'] * b['rows']:,.0f}, throws away {b['loops'] * (b['joined'] + b['filtered']):,.0f}, {b['ms']:,.0f} ms, from disk {b['disk']:,}" for b in map(n_, up[:3])), flush=True)
            parts = sorted(walk(top), key=lambda y: -(y[1]['Shared Read Blocks'] + y[1]['Shared Hit Blocks']))[:int(opt.get('nodes', 5))]
            for x, own in parts:
                if own['Shared Read Blocks'] + own['Shared Hit Blocks'] < 100: continue
                print(f"   {x['Node Type']} {x.get('Index Name', '')} {x.get('Relation Name', '')} | loops {x['Actual Loops']:,}, rows each {x['Actual Rows']:,}, expected {x['Plan Rows']:,}, taken out again {x.get('Rows Removed by Index Recheck', 0):,} by the check and {x.get('Rows Removed by Filter', 0):,} by the rest | own blocks {own['Shared Read Blocks'] + own['Shared Hit Blocks']:,}, from disk {own['Shared Read Blocks']:,} in {own['Shared I/O Read Time']:,.0f} ms | whole pages in place of rows {x.get('Lossy Heap Blocks', 0):,} | helpers {x.get('Workers Launched', 0)}", flush=True)
    print(f"SENT AS PARAMETERS: another plan in {len(differs_)} of {sum(k[2].startswith('sent') for k in shapes_)}" + (': ' + ', '.join(f'{a} {b}' for a, b in differs_) if differs_ else ''), flush=True)
    gate_ = opt.get('gate'); slow_ = []
    if gate_:
        for name in opt['gated'].split(','):
            a, b = ms_.get((name, 'all its kinds', 'today')), ms_.get((name, 'all its kinds', gate_)); fine_ = a is not None and b is not None and b <= max(1.15 * a, a + 50); slow_ += [] if fine_ else [name]; print(f"GATE, search {name}, emptied, one at a time: today {a and round(a)}, {gate_} {b and round(b)} ms | {'KEPT' if fine_ else 'BROKEN'}", flush=True)
    sys.exit(1 if slow_ else 0)
if opt['do'] == 'parts':  # what the time of a text that is left consists of: each line adds one piece of work to the line above it
    for r in [r for x in opt.get('numbers', '109,35,111').split(',') for r in served if r['name'] == x]:
        for part, kinds in (('issues', ['issue']), ('comments, asks and messages', ['comment', 'ask', 'message'])):
            kinds = [k for k in r['kinds'] if k in kinds]
            if not kinds: continue
            whole_ = statement(FORM, r['query'], kinds, r['at']); head = whole_[:whole_.index('status_comment_versions as materialized (')].rstrip().rstrip(','); head_ = whole_[:whole_.index('text_matched as materialized (')].rstrip().rstrip(','); k = ' and v.kind = any(array[' + ','.join(map(lit, kinds)) + '])'
            i = STATEMENT.index(INNER); rest = STATEMENT[i + len(INNER):STATEMENT.index('          offset 0) v, q\n   where v.search @@ q.tsq\n', i)].replace(MARK, r['at'])
            reading = lambda what: f"{head_} select {what} from (select v.id{', v.search' if 'search' in what else ''} from text_versions v, q where {condition(sides(r['query']), kinds, 'blind')}{k}{rest} offset 0) v, q"
            steps = [('the rows found', reading('count(*)')), ('+ their word lists read', reading('sum(length(v.search))')), ('+ each tested by the query', reading('count(*) filter (where v.search @@ q.tsq)'))]
            for cte, after, said in (('text_matched', 'text_standing', '+ matches ranked'), ('text_standing', 'text_bounds', '+ which stand and may be counted'), ('text_bounds', 'text_visible', '+ who may see them, for the border'), ('text_visible', 'text_overfull', '+ the texts above the border')): steps.append((said, whole_[:whole_.index(f'{after} as materialized (')].rstrip().rstrip(',') + f' select count(*) from {cte}'))
            steps.append(('the whole statement', whole_)); before = (0.0, 0, 0); left = matched_ = None
            for said, text_ in steps:
                value = None; got = []
                for n in range(7):
                    text, code, c = run(SET + f"prepare z_w{TYPES} as {text_};\nexplain (analyze, buffers, timing off, format json) {call(r['query'], r['project'], VIEW())};\nrollback;\n")
                    if c: stop(f'{said}: the database refuses with {code}')
                    plan = json.loads(text[text.index('['):])[0]; got.append((plan['Execution Time'], plan['Plan']['Shared Hit Blocks'], plan['Plan']['Shared Read Blocks']))
                if said in ('the rows found', '+ matches ranked'):
                    text, code, c = run(SET + f"prepare z_w{TYPES} as {text_};\n{call(r['query'], r['project'], VIEW())};\nrollback;\n"); value = int(float(text.strip() or 0)); left = value if left is None else left; matched_ = value if said.startswith('+') else matched_
                ms, hit, disk = (S.median(x[i] for x in got[2:]) for i in range(3)); per = left if matched_ is None or said == '+ matches ranked' else matched_; runs_ = dict(do='parts', name=r['name'], part=part, step=said, ms=ms, hit=hit, disk=disk, texts=per); keep.write(json.dumps(runs_) + '\n'); keep.flush()
                print(f"PARTS {r['name']}, {part}: {said}{'' if value is None else f' ({value:,})'}: {ms:,.0f} ms in all, {ms - before[0]:+,.0f} ms = {(ms - before[0]) * 1000 / max(per, 1):,.0f} microseconds for each of {per:,} texts | pages {hit + disk:,.0f} in all, {hit + disk - before[1]:+,.0f}, from disk {disk:,.0f}", flush=True); before = (ms, hit + disk) if said != 'the whole statement' else before
    sys.exit(0)
evict = sure("select p.oid::regproc from pg_proc p where p.proname = 'pg_buffercache_evict_all'"); evict = evict[0][0] if evict else None; runs = []
def nodes(x):
    yield x
    for y in x.get('Plans', []): yield from nodes(y)
def timed(form, r, how, note=True):
    text, code, c = run(SET + f"prepare z_w{TYPES} as {statement(form, r['query'], r['kinds'], r['at'])};\nexplain (analyze, buffers, timing off, format json) {call(r['query'], r['project'], VIEW())};\nrollback;\n")
    if c: one = dict(ms=LIMIT * 1000.0, disk=None, hit=None, used=None, onthespot=None, lossy=None, code=code)
    else: plan = json.loads(text[text.index('['):])[0]; top = plan['Plan']; one = dict(ms=plan['Planning Time'] + plan['Execution Time'], disk=top['Shared Read Blocks'], hit=top['Shared Hit Blocks'], used=any('z_pairs' in str(n.get('Index Name')) for n in nodes(top)), onthespot=sum(n.get('Rows Removed by Filter', 0) * n.get('Actual Loops', 1) + n['Actual Rows'] * n.get('Actual Loops', 1) for n in nodes(top) if 'word_pairs' in str(n.get('Filter'))), lossy=sum(n.get('Lossy Heap Blocks', 0) for n in nodes(top)), code=None)
    if note: runs.append(dict(do='time', form=form, name=r['name'], how=how, **one))
def five(form, how, served=served):
    for i in range(0, len(served), 5):
        if how.endswith('emptied'): sure(f'select * from {evict}()')
        T_ = [threading.Thread(target=timed, args=(form, r, how)) for r in served[i:i + 5]]; [t.start() for t in T_]; [t.join() for t in T_]
if len(served) < 5: stop('too few phrases')
for form in ('today', FORM): [timed(form, r, '', False) for r in served]
for k in range(int(opt.get('rounds', 2))):
    for form in ('today', FORM) if k % 2 == 0 else (FORM, 'today'): [timed(form, r, 'alone, in memory') for r in served]; five(form, 'five at once, in memory')
if evict: [five(form, 'five at once, emptied') for form in (FORM, 'today')]
KINDS_ = {'issues alone': ['issue'], 'the other kinds alone': ['comment', 'ask', 'message']}; every_ = [r for r in served if set(r['kinds']) == set(ALL)]
for part, kinds_ in KINDS_.items():
    some = [dict(r, kinds=kinds_, part=part) for r in every_]; [timed(FORM, r, '', False) for r in some]; five(FORM, f'{part}, five at once, in memory', some)
    if evict: five(FORM, f'{part}, five at once, emptied', some)
keep.writelines(json.dumps(r) + '\n' for r in runs); at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]
for how in ('alone, in memory', 'five at once, in memory', 'five at once, emptied') + tuple(f'{part}, five at once, {m}' for part in KINDS_ for m in ('in memory', 'emptied')):
    for form in ('today', FORM):
        x = [r for r in runs if r['how'] == how and r['form'] == form]; ms = [r['ms'] for r in x]
        if x: print(f"TIME {form}, {how} | {len(x)} searches | ms: middle {S.median(ms):.0f}, 95 of 100 {at(ms, .95):.0f}, largest {max(ms):.0f} | over 600 ms {sum(m > 600 for m in ms)}, over 1 s {sum(m > 1000 for m in ms)}, no answer in {LIMIT} s {sum(r['code'] is not None for r in x)} | blocks from disk, middle {S.median(r['disk'] or 0 for r in x):.0f}, all blocks {S.median((r['disk'] or 0) + (r['hit'] or 0) for r in x):.0f} | through the index of pairs {sum(bool(r['used']) for r in x)}, pairs worked out on the spot in {sum(bool(r['onthespot']) for r in x)} searches, for {sum(r['onthespot'] or 0 for r in x):,.0f} texts | whole pages in place of rows {sum(r['lossy'] or 0 for r in x):,}")
print('EACH SEARCH, five at once, in memory, the middle of its runs: number, today ms, pairs ms |', ' | '.join(f"{r['name']} {S.median(x['ms'] for x in runs if x['name'] == r['name'] and x['form'] == 'today' and x['how'].startswith('five at once, in')):.0f} {S.median(x['ms'] for x in runs if x['name'] == r['name'] and x['form'] == FORM and x['how'].startswith('five at once, in')):.0f}" for r in served)); sys.exit(0)
