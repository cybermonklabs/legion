"""words.py <replay.json> <out dir> db=<database> places=yes table=z_places.documents final=a|b more=<forms> ...: docs.py with the last form of W (words-build.sql), as a statement (V) and as functions.
  F, H  one function that gives one row for each document; it says that it gives 1,000 or 30,000 rows
  G     one function that gives one row for each word; it says 100,000
  a     words_no has an index; b: it has none, and the documents' own table is read whole
  behind=<n>  the rows of n documents are made another version's for a while, and the answers must stay the same
  then=<file>  goes on with that file, once the searches of each sort are chosen
The rest is docs.py:
docs.py <replay.json> <out dir> [db=z_fill_a] [most=400] [big=20] [five=6] [aims=7350,12000,21000] [table=public.document_search] [places=z_places.words] [skip=lists] [limit=60] [burst=yes] [untouched=yes] [more=W]

The documents part of the program's read of the words, for each recorded search at a past time that may find documents, in these forms:
  A  today's: the word index is asked for the query itself, phrases and all
  B  #17925's: the word index is asked for the words alone, by a CASE that PostgreSQL works out while it plans
  C  B with the CASE in a sub-select, so that the planner sees no value
  D  B, with a condition that is never false but has a price, so that the planner does not read the whole table
  W, K  (with places=yes) the words' places from z_places.words or z_places.parts, read for the words of the search alone; Y is W with the first place of each word alone, a control
  O  C, where each document's words are unpacked once, for the phrase test and the rank together
Three passes, each printed when it ends: how many documents each search finds and the way that each form takes to them; the rows of
C and their order beside today's; and for the searches with the most documents the time and blocks of each form with all in memory
(each runs two times and the second counts), with and without the rank. Then searches made of the commonest words of the copy, five for
each wanted number of documents: alone and five at once, with and without helpers. It prints numbers and ids of searches, no word.
Exit 1: a form gives other rows or another order than today's. Exit 2: it proves nothing.
"""
import atexit, collections, json, os, random, re, statistics as S, subprocess, sys, threading, time, traceback, urllib.parse as U
HERE = os.path.dirname(os.path.abspath(__file__)); opt = dict(a.split('=', 1) for a in sys.argv[3:]); rows = json.load(open(sys.argv[1])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
sys.excepthook = lambda *e: (traceback.print_exception(*e), sys.stdout.flush(), sys.stderr.flush(), os._exit(2))
def stop(why): print('PROVES NOTHING:', why); sys.stdout.flush(); os._exit(2)  # threads that still write must not keep it alive
def q(v): return 'null' if v is None else str(v) if isinstance(v, int) else "'" + (v if isinstance(v, str) else json.dumps(v)).replace("'", "''") + "'"
p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt.get('db', 'z_fill_a')))
PROGRAM = '-c jit=off -c default_transaction_isolation=read\\ committed -c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=3 -c standard_conforming_strings=on'
def psql(text, may=False):
    r = subprocess.run(['psql', dsn, '-XqAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': PROGRAM})
    if r.returncode and may and 'statement timeout' in r.stderr: return None
    if r.returncode: stop('a statement failed: ' + ' '.join(w for w in r.stderr.split() if w.isalpha())[:80])
    return r.stdout
WORDS = "(case when $2 = '' or querytree(q.tsq) = 'T' then q.tsq else regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery end)"
TABLE = opt.get('table', 'public.document_search'); NAME = TABLE.split('.')[-1]; opener, docs = re.sub(r'(?<![\w.])(public\.)?document_search\b', TABLE, open(os.path.join(HERE, 'docs-8651.sql')).read()).split('\n--DOCUMENTS\n'); cut = docs.index('union all'); one, two = docs[:cut], docs[cut:]
ASKED = '     and v.search @@ q.tsq and '; RANK = 'ts_rank_cd(v.search, q.tsq, 32)'
if one.count(ASKED) != 1 or docs.count(RANK) != 2: stop('the documents part is not the one this script knows')
phrase = f"     and (case when {WORDS} = q.tsq then true when a.project_key = $2 then v.search @@ q.tsq else false end)\n     and "
FORM = {'A': one + two, 'B': one.replace(ASKED, f"     and v.search @@ {WORDS}\n" + phrase) + two, 'C': one.replace(ASKED, f"     and v.search @@ (select {WORDS} from q)\n" + phrase) + two}
FORM['D'] = FORM['B'].replace(f'v.search @@ {WORDS}\n', f"v.search @@ {WORDS}\n     and (case when v.number < 0 then to_tsvector('english', v.number::text)::text else '' end) is not null\n", 1); SHOWN = opt.get('lists', 'ABCO')
if FORM['D'] == FORM['B'] or 'A' not in SHOWN or 'C' not in SHOWN: stop('form D was not made, or A and C are not shown')
JOINED = 'join projects p on p.key = a.project_key, q'; part = FORM['C'][:-len(two)]
if part.count(JOINED) != 1 or part.count(RANK) != 1 or part.count('v.search @@ q.tsq else false') != 1: stop('the join of the documents part is not the one this script knows')
FORM['O'] = part.replace(JOINED, "join projects p on p.key = a.project_key cross join lateral (select v.search || ''::tsvector as search where a.project_key = p.key and v.created_at <= '@CUT@'::timestamptz offset 0) once, q").replace(RANK, RANK.replace('v.search', 'once.search')).replace('v.search @@ q.tsq else false', 'once.search @@ q.tsq else false') + two
PLACES = bool(opt.get('places')); MORE = opt.get('more', 'WK') if PLACES else ''; EMPTY = bool(opt.get('empty'))
if PLACES:
    ASK = r"""array(select distinct replace(replace(m[1], '''''', ''''), '\\', '\') from q, regexp_matches(q.tsq::text, '''((?:[^'']|'''')*)''', 'g') m)"""
    WORD = lambda c: r"""'''' || replace(replace(@, '\', '\\'), '''', '''''') || ''''""".replace('@', c)
    def places(once):
        t = one
        for a, b in (('a.id, a.issue_key, a.project_key, a.slug, a.name, v.created_at, ', 'n.artifact_id as id, n.issue_key, n.project_key, null::text as slug, null::text as name, n.created_at, '),
                     (f'from {TABLE} v\n    join artifacts a on a.id = v.artifact_id', f'from z_places.numbers n\n    join ({once}) once on once.no = n.no'), ('p.key = a.project_key', 'p.key = n.project_key'),
                     ("a.kind = 'doc'", 'n.is_doc and n.present and not exists (select 1 from z_places.owed o where o.artifact_id = n.artifact_id)'), ('ad.artifact_id = a.id', 'ad.artifact_id = n.artifact_id'), ('v.search', 'once.search'), ('v.created_at', 'n.created_at')):
            if a not in t: stop('the form with places was not made: ' + a[:20])
            t = t.replace(a, b)
        if re.search(r'\b[av]\.', t): stop('the form with places still names the documents')
        return t
    def owing(words):
        t = one
        for a, b in (('a.id, a.issue_key, a.project_key, a.slug, a.name, v.created_at, ', 'o.artifact_id as id, o.issue_key, o.project_key, null::text as slug, null::text as name, o.created_at, '),
                     (f'from {TABLE} v\n    join artifacts a on a.id = v.artifact_id', f'from z_places.owed o\n    cross join lateral (select {words} as search offset 0) once'), ('p.key = a.project_key', 'p.key = o.project_key'),
                     ("a.kind = 'doc'", 'o.is_doc'), ('ad.artifact_id = a.id', 'ad.artifact_id = o.artifact_id'), ('v.search', 'once.search'), ('v.created_at', 'o.created_at')):
            if a not in t: stop('the form for the documents without rows was not made: ' + a[:20])
            t = t.replace(a, b)
        return 'union all\n  ' + t
    OF_WORDS = f"select w.no, string_agg({WORD('w.word')} || case when w.places = '' then '' else ':' || @P@ end, ' ')::tsvector as search from z_places.words w where w.word = any({ASK}) group by w.no offset 0"
    ROWS = {'W': places(OF_WORDS.replace('@P@', 'w.places'))}; FORM['Y'] = places(OF_WORDS.replace('@P@', "split_part(w.places, ',', 1)")) + two
    ROWS['K'] = places(f"select w.no, case when count(*) = 1 then (array_agg(w.search))[1] else string_agg(w.search::text, ' ')::tsvector end as search from z_places.parts w where w.part = any(array(select distinct (hashtext(x) & 127)::smallint from unnest({ASK}) x)) and w.search @@ (select string_agg({WORD('x')}, ' | ')::tsquery from unnest({ASK}) x) group by w.no offset 0")
    for f in 'WK': FORM[f] = ROWS[f] + two; FORM[f + ', words made'] = ROWS[f] + owing("public.search_vector('', public.search_document_text(o.markdown))") + two; FORM[f + ', words stored'] = ROWS[f] + owing('o.search') + two
IDS = lambda text: set(psql(text).split()) if PLACES and opt.get('untouched') else set()
TOUCHED = IDS("select n.artifact_id from z_places.numbers n join public.document_search d using (artifact_id) where n.present and n.created_at <> d.created_at"); NEWER = set(); KNOWN = collections.Counter(); ODD = {}
def newer(): NEWER.clear(); NEWER.update(IDS("select r.artifact_id from z_places.replaced r join z_places.numbers n on n.no = r.new_no and n.present") if psql("select to_regclass('z_places.replaced') is not null").strip() == 't' else ())
newer()
def trimmed(got):  # untouched=yes: without those documents; what was left out, and why the whole answers differ, is counted
    if not TOUCHED: return got
    lines = {f: None if t is None else t.splitlines(keepends=True) for f, t in got.items()}; new = {f: None if t is None else ''.join(l for l in t if l.split('\t')[0] not in TOUCHED) for f, t in lines.items()}
    for f, t in lines.items():
        if t is None: continue
        KNOWN[f + ' rows'] += len(t); KNOWN[f + ' rows left out'] += sum(l.split('\t')[0] in TOUCHED for l in t); KNOWN[f + ' rows of a document with a replaced version'] += sum(l.split('\t')[0] in NEWER and l.split('\t')[0] not in TOUCHED for l in t)
        if f in MORE and lines.get('A') is not None:
            odd = {l.split('\t')[0] for l in set(lines['A']) ^ set(t)}; KNOWN[f + ' answers whole'] += 1; KNOWN[f + ' of them not as today'] += lines['A'] != t
            for x in odd: ODD.setdefault(f, set()).add(x)
    return new
def reasons():
    if not TOUCHED: return
    print('WITHOUT THE DOCUMENTS whose text the trial of the writes changed in the places alone:', len(TOUCHED), 'documents |', ', '.join(f'{k} {v}' for k, v in sorted(KNOWN.items())))
    for f, odd in ODD.items():
        print(f'WHY the whole answers of {f} differ from today: {len(odd)} documents differ in a row or a rank,', len(odd & TOUCHED), 'of them are among those', len(TOUCHED))
        for x in sorted(odd)[:3]: print('   one that differs:', psql(f"select left(d.artifact_id::text, 8), 'today its version is of', d.created_at::timestamptz(0), 'and its words are', length(d.search), '| in the places it is number', n.no, 'version', n.version, 'of', n.created_at::timestamptz(0), 'and has', (select count(*) from unnest(d.search) u join z_places.words w on w.word = u.lexeme collate \"C\" and w.no = n.no), 'of these words' from public.document_search d join z_places.numbers n using (artifact_id) where n.present and d.artifact_id = '{x}'").strip().replace('\t', ' '))
FINAL = opt.get('final')
if FINAL:
    # The last form of W. The documents' own table holds the number of each document's rows (words_no) and the version that they belong to (words_version). A document whose version is another gives its stored words.
    # a: words_no has an index, and so has the question which documents are behind. b: no index, so the last step of a write can stay in its page; the table is read whole.
    # V is the statement by itself; F and H are the function that gives one row for each document (it says 1,000 and 30,000 rows); G is the function that gives one row for each word (100,000).
    RULE = """((d.project_key is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or d.project_key in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or (d.project_key is null and (((select public.dispatch_viewer_open())) or (d.owner is not null and d.parties && ((select public.dispatch_viewer_parties()))::text[]))))"""
    # The table has three policies, and a row is shown if one of them allows it: the rule above for the role of a request, every row for each other role, every row for dispatch_open. The function runs with its owner's rights, so it carries them all; dispatch_request_role() also looks at the role that the session has set, and it is false for dispatch_open.
    if opt.get('rule') == 'three': RULE = f"((not (select public.dispatch_request_role())) or {RULE})"
    JOINED_ = f"string_agg({WORD('w.word')} || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector"; FRESH = 'd.words_version = d.number'; BEHIND = 'd.words_version is distinct from d.number'
    OFWORDS = f"select w.no, {JOINED_} as search from z_places.document_words w where w.word = any(@ASK@) group by w.no"; ROWSOF = 'select w.no, w.word, w.places from z_places.document_words w where w.word = any(@ASK@)'
    if FINAL == 'b':
        BYDOC = f"select d.artifact_id, d.created_at, case when {FRESH} then s.search else d.search end as search from z_places.documents d left join ({OFWORDS}) s on s.no = d.words_no where (s.no is not null or {BEHIND}) and {RULE}"
        BYWORD = f"select d.artifact_id, d.created_at, w.word, w.places, case when {BEHIND} then d.search end as stored from z_places.documents d left join ({ROWSOF}) w on w.no = d.words_no and {FRESH} where (w.no is not null or {BEHIND}) and {RULE}"
    else:
        BYDOC = f"select d.artifact_id, d.created_at, s.search from ({OFWORDS}) s join z_places.documents d on d.words_no = s.no and {FRESH} where {RULE} union all select d.artifact_id, d.created_at, d.search from z_places.documents d where {BEHIND} and {RULE}"
        BYWORD = f"select d.artifact_id, d.created_at, w.word, w.places, null::tsvector as stored from ({ROWSOF}) w join z_places.documents d on d.words_no = w.no and {FRESH} where {RULE} union all select d.artifact_id, d.created_at, null, null, d.search from z_places.documents d where {BEHIND} and {RULE}"
    made_ = ''
    for name, gives, rows__, body in (('words_by_document_1000', 'search tsvector', 1000, BYDOC), ('words_by_document_30000', 'search tsvector', 30000, BYDOC), ('words_by_word', 'word text, places text, stored tsvector', 100000, BYWORD)):
        made_ += f"drop function if exists z_places.{name}(text[]);\ncreate function z_places.{name}(asked text[]) returns table (artifact_id uuid, created_at timestamptz, {gives}) language sql stable security definer parallel safe rows {rows__} set search_path = pg_catalog, public, pg_temp as $f$ {body.replace('@ASK@', 'asked')} $f$;\n"
    # P is F's body in plpgsql: return query may use helper processes, and a set-returning function in the language sql may not. Its settings are those of the program's search_texts_copied
    made_ += f"drop function if exists z_places.words_by_document_helped(text[]);\ncreate function z_places.words_by_document_helped(asked text[]) returns table (artifact_id uuid, created_at timestamptz, search tsvector) language plpgsql stable security definer rows 1000 set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_custom_plan set max_parallel_workers_per_gather = {opt.get('helpers', '2')} set parallel_setup_cost = 10 set parallel_tuple_cost = 0 set min_parallel_index_scan_size = 0 as $f$ #variable_conflict use_column\nbegin return query {BYDOC.replace('@ASK@', 'asked')}; end $f$;\n"
    psql(('drop index if exists z_places.documents_words_no; drop index if exists z_places.documents_behind;\n' if FINAL == 'b' else 'create unique index if not exists documents_words_no on z_places.documents (words_no); create index if not exists documents_behind on z_places.documents (artifact_id) where words_version is distinct from number;\n') + 'vacuum (analyze) z_places.documents;\n' + made_)
    def final(source):
        t = one
        for a, b in ((f'from {TABLE} v\n', f'from ({source}) v\n'), ('a.slug, a.name, ', 'null::text as slug, null::text as name, ')):
            if t.count(a) != 1: stop('the last form was not made: ' + a[:20])
            t = t.replace(a, b)
        return t + two
    FORM['V'] = final(BYDOC.replace('@ASK@', ASK)); FORM['F'] = final(f'select * from z_places.words_by_document_1000({ASK})'); FORM['H'] = final(f'select * from z_places.words_by_document_30000({ASK})'); FORM['P'] = final(f'select * from z_places.words_by_document_helped({ASK})')
    FORM['G'] = final(f"select w.artifact_id, w.created_at, case when bool_or(w.word is null) then (array_agg(w.stored))[1] else {JOINED_} end as search from z_places.words_by_word({ASK}) w group by w.artifact_id, w.created_at")
    FORM['Z'] = FORM['V'].replace(FRESH, 'true').replace(BEHIND, 'false')  # a control: it does not ask whether the rows are of the present version
BROKEN = FORM['C'].replace('then v.search @@ q.tsq else false end)', 'then true else false end)', 1)
if BROKEN == FORM['C']: stop('the control breaks nothing')
for f in 'AC' if 'forms' not in opt else '': FORM[f + ' without rank'] = FORM[f].replace(RANK, '0::real')
TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'; LIMIT = opt.get('limit', '60')
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local statement_timeout = '{LIMIT}s';\n"
viewer = psql("""select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)""").strip()
who = {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}
def args(r): ask = dict(U.parse_qsl(U.urlsplit(r['target']).query)); return ask.get('project', ''), ', '.join(q(v) for v in (r['query'], ask.get('project', ''), 100, r['query'], '{}', '', '', None, who, r.get('viewer', viewer)))
COUNTED = 'select count(*), sum(r)'
def prepared(f, r, select):
    if f in 'WKYVFHGZP' and r.get('T'): f = 'C'
    sees = '' if not FINAL or opt.get('rule') == 'three' else 'set local dispatch.viewer_open = false;\nset local dispatch.viewer_sees = ' + q(','.join(json.loads(r.get('viewer', viewer))['sees'])) + ';\n'
    if f[0] in 'WKYVFHGZP' and select == COUNTED: return sees + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect max(b.n), max(b.s), count(a.name) from (select m.*, count(*) over () as n, sum(m.r) over () as s from ({FORM[f].replace('@CUT@', r['as_of'])}) m order by m.r desc, m.created_at desc, m.id limit 100) b join artifacts a on a.id = b.id;\n"
    return sees + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\n{select} from ({(BROKEN if f == 'X' else FORM[f]).replace('@CUT@', r['as_of'])}) m;\n"
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
def planned(f, r, how):
    got = psql(BEGIN + prepared(f, r, COUNTED) + f"explain ({how}format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
    return None if got is None else json.loads(got)[0]
def way(plan):
    for n in nodes(plan['Plan']):
        if n.get('Relation Name') == NAME and '@@' in str(n.get('Recheck Cond', '')) + str(n.get('Filter', '')): return ('index' if n['Node Type'] == 'Bitmap Heap Scan' else 'whole table' if n['Node Type'] == 'Seq Scan' else n['Node Type'] + ' ' + n.get('Index Name', '')), n['Plan Rows'], n['Total Cost']
    return 'other', 0, 0
print('SERVER', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('random_page_cost', 'seq_page_cost', 'cpu_operator_cost', 'cpu_tuple_cost', 'effective_cache_size', 'max_parallel_workers_per_gather', 'shared_buffers', 'debug_io_direct')").strip())
print('DOCUMENTS HERE', psql("select 'pages', c.relpages, 'rows', c.reltuples::bigint, 'outside pages', t.relpages, 'outside chunks', t.reltuples::bigint, 'word index pages', (select relpages from pg_class where oid = 'public.document_search_vector'::regclass) from pg_class c join pg_class t on t.oid = c.reltoastrelid where c.oid = '" + TABLE + "'::regclass").strip().replace('\t', ' '))
print('PACKED', psql(f"select 'packed as', (select string_agg(k || ' ' || n, ', ') from (select coalesce(pg_column_compression(search), 'nothing') k, count(*) n from {TABLE} group by 1) x), '| 200 documents, bytes: stored', round(avg(pg_column_size(search))), 'unpacked', round(avg(pg_column_size(search || ''::tsvector))), 'words', round(avg(length(search))) from (select search from {TABLE} order by md5(artifact_id::text) limit 200) x").strip().replace('\t', ' '))
print('THEIR SIZES', psql("select count(*), 'sum', sum(s), 'middle', percentile_cont(0.5) within group (order by s), 'p95', percentile_cont(0.95) within group (order by s), 'largest', max(s), 'outside', count(*) filter (where s > 2000) from (select pg_column_size(search) s from " + TABLE + ") x").strip().replace('\t', ' '))
want = [r for r in rows if r.get('as_of') and (r['kinds'] == 'all' or 'document' in str(r['kinds']))][:int(opt.get('most', 400))]
if not want: stop('no recorded search may find documents')
if opt.get('early'): exec(compile(open(os.path.join(HERE, opt['early'])).read(), opt['early'], 'exec'))
LISTS = 'lists' not in opt.get('skip', '').split(',')
made, bad, t0 = [], 0, time.time(); byn = {}
BEHIND_N = int(opt.get('behind', 0)) if FINAL else 0; BACK = 'update z_places.documents d set words_no = -b.was_no from z_places.behind b where b.artifact_id = d.artifact_id; update z_places.documents d set words_no = b.was_no, words_version = b.was_version from z_places.behind b where b.artifact_id = d.artifact_id; drop table z_places.behind;\nvacuum (analyze) z_places.documents;'
if FINAL and psql("select to_regclass('z_places.behind') is not null").strip() == 't': psql(BACK); print('the documents that an earlier run left behind are as they were')
if BEHIND_N:  # these documents' rows belong to an older version here, and hold another document's words: a form that does not ask the version answers otherwise
    later = "select n.artifact_id from z_places.numbers n join public.document_search x using (artifact_id) where n.present and n.created_at <> x.created_at" if psql("select to_regclass('z_places.numbers') is not null").strip() == 't' else 'select null::uuid'
    psql(f"""create table z_places.behind as select artifact_id, words_no as was_no, words_version as was_version, coalesce(lead(words_no) over (order by o), first_value(words_no) over (order by o)) as other_no
  from (select artifact_id, words_no, words_version, md5(artifact_id::text || 'behind') as o from z_places.documents where words_version = number and (artifact_id in ({later}) or artifact_id in (select artifact_id from z_places.documents where words_version = number order by md5(artifact_id::text || 'behind') limit {BEHIND_N}))) x;
update z_places.documents d set words_no = -b.other_no, words_version = d.number - 1 from z_places.behind b where b.artifact_id = d.artifact_id; update z_places.documents d set words_no = b.other_no from z_places.behind b where b.artifact_id = d.artifact_id;
vacuum (analyze) z_places.documents;""")
    atexit.register(lambda: psql(BACK)); print('BEHIND:', psql(f"select count(*), 'documents stand behind: their rows belong to an older version and hold another document''s words. Among them those that the trial of the writes changed in the old form''s tables:', count(*) filter (where artifact_id in ({later})) from z_places.behind").strip().replace('\t', ' '), '| nobody is left out', flush=True)
CONTROL_Z = collections.Counter()
def passed(what): print(f'-- {what} {time.time() - t0:.0f} s', flush=True)
ms = lambda v: 'over the limit' if v is None else f'{v:.0f}'
if LISTS:
    for r in want:
        project, a = args(r)
        size = psql(BEGIN + f"set local enable_seqscan = off;\nprepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect count(*), coalesce(sum(size), 0), count(*) filter (where mine), coalesce(sum(size) filter (where mine), 0), (select q.tsq::text ~ '<[0-9]*-?>' from q), (select q.tsq::text ~ '!' from q), (select numnode(q.tsq) from q), (select querytree(q.tsq) = 'T' from q) from (select pg_column_size(v.search) as size, ($2 = '' or a.project_key = $2) and v.created_at <= '{r['as_of']}'::timestamptz as mine from {TABLE} v join public.artifacts a on a.id = v.artifact_id, q where querytree(q.tsq) <> 'T' and v.search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery offset 0) d;\nexecute z_d({a});\nrollback;\n").strip('\n').split('\t')
        m = dict(n=r['n'], mode=r['mode'], one=bool(project), found=int(size[0]), bytes=int(size[1]), mine=int(size[2]), mine_bytes=int(size[3]), phrase=size[4] == 't', minus=size[5] == 't', nodes=int(size[6] or 0), forms={})
        for f in SHOWN + MORE: w = way(planned(f, r, '')); m['forms'][f] = dict(way=w[0], estimate=w[1], cost=w[2])
        r['T'] = size[7] == 't'; made.append(m); byn[r['n']] = r
    SHAPE = {f: collections.Counter(m['forms'][f]['way'] for m in made) for f in SHOWN + MORE}; KIND = lambda ms: f"{len(ms)} (one project {sum(m['one'] for m in ms)}, with a phrase {sum(m['phrase'] for m in ms)}, by meaning {sum(m['mode'] == 'meaning' for m in ms)})"
    print('SEARCHES THAT MAY FIND DOCUMENTS', KIND(made))
    for f in SHOWN + MORE: print('WAY', f, dict(SHAPE[f]), '| through the whole table:', KIND([m for m in made if m['forms'][f]['way'] == 'whole table']))
    v = sorted(m['mine'] for m in made); b = sorted(m['mine_bytes'] for m in made); at = lambda v, p: v[min(len(v) - 1, int(len(v) * p))]
    print('FOUND DOCUMENTS of the project and the time: middle', at(v, .5), 'p75', at(v, .75), 'p95', at(v, .95), 'most', v[-1], '| MB: middle', round(at(b, .5) / 1e6), 'p75', round(at(b, .75) / 1e6), 'p95', round(at(b, .95) / 1e6), 'most', round(b[-1] / 1e6)); passed('ways')
    for m in made:
        r = byn[m['n']]; got = {f: psql(BEGIN + prepared(f, r, 'select m.id, m.created_at, m.r').replace(') m;', ') m order by m.r desc, m.created_at desc, m.id;') + f"execute z_d({args(r)[1]});\nrollback;\n", may=True) for f in ''.join(x for x in SHOWN if x != 'B') + ('X' if m['phrase'] and m['one'] else '') + MORE + ('Z' if BEHIND_N else '')}; got = trimmed(got)
        if BEHIND_N and got['A']: CONTROL_Z['recorded'] += 1; CONTROL_Z['recorded other'] += got['Z'] != got['A']
        m['rows'] = None if got['A'] is None else got['A'].count('\n'); m['same'] = None if None in (got['A'], got['C']) else got['A'] == got['C']; m['same_once'] = None if None in (got['A'], got.get('O')) else got['A'] == got['O']; m['same_d'] = None if None in (got['A'], got.get('D')) else got['A'] == got['D']; m['same_places'] = {f: None if None in (got['A'], got.get(f)) else got['A'] == got[f] for f in MORE}; m['control'] = got.get('X') and got['X'] != got['A']
        if m['same'] is False: bad += 1; print('DIFFERS FROM TODAY', m['n'], m['rows'], 'rows today,', got['C'].count('\n'), 'with C')
    if any(m['same_once'] is False for m in made): bad += 1; print('O DIFFERS FROM TODAY in', sum(m['same_once'] is False for m in made))
    if 'O' in SHOWN: print('O GIVES THE SAME ROWS IN THE SAME ORDER', sum(bool(m['same_once']) for m in made), 'of', len(made))
    if 'D' in SHOWN: wrong = [m['n'] for m in made if m['same_d'] is False]; bad += bool(wrong); print('D GIVES THE SAME ROWS IN THE SAME ORDER', sum(bool(m['same_d']) for m in made), 'of', len(made), '| differs in', wrong[:20])
    if PLACES:
        for f in MORE: wrong = [m['n'] for m in made if m['same_places'][f] is False]; bad += bool(wrong); print(f, 'GIVES THE SAME ROWS, RANKS AND ORDER AS TODAY', sum(bool(m['same_places'][f]) for m in made), 'of', len(made), '| with a row', sum(bool(m['same_places'][f] and m['rows']) for m in made), '| asked in the old way, since no word must be there:', sum(bool(byn[m['n']].get('T')) for m in made), '| differs in', wrong[:20], '| not compared', sum(m['same_places'][f] is None for m in made))
    yes = [m for m in made if m['same']]; print('C GIVES THE SAME ROWS IN THE SAME ORDER', len(yes), 'of', len(made), '| of them with a row', KIND([m for m in yes if m['rows']]), '| rows compared', sum(m['rows'] for m in yes), '| not compared, over the limit:', sum(m['same'] is None for m in made))
    print('CONTROL: C without its phrase test gives other rows than today in', sum(bool(m['control']) for m in made), 'of', sum(m['phrase'] and m['one'] for m in made), 'searches with a phrase in one project'); passed('rows and order')
    big = sorted(made, key=lambda m: -m['mine_bytes'])[:int(opt.get('big', 20))]
    for m in big:
        for f in [f for f in FORM if f != 'Y' and ('forms' not in opt or f in opt['forms'])]:
            h = 'analyze, buffers, timing off, '; r = byn[m['n']]; ran = planned(f, r, h); ran = planned(f, r, h) if ran else None
            m['forms'].setdefault(f, {}).update(ms=ran and ran['Execution Time'], blocks=ran and ran['Plan']['Shared Hit Blocks'] + ran['Plan']['Shared Read Blocks'], disk=ran and ran['Plan']['Shared Read Blocks'], helpers=max([n.get('Workers Launched', 0) for n in nodes(ran['Plan'])], default=0) if ran else None)
    for m in made: out.write(json.dumps(m) + '\n')
    out.flush()
    ms = lambda v: 'over the limit' if v is None else f'{v:.0f}'
    if 'forms' not in opt:
        print('search | project | phrase | minus | found | MB | of the project and the time | MB | rows | A ms, way | B ms, way | C ms, way | A without rank | C without rank | blocks A | B | C | from disk C')
        for m in big:
            F = m['forms']; print(m['n'], '|', 'one' if m['one'] else 'every', '|', 'yes' if m['phrase'] else 'no', '|', 'yes' if m['minus'] else 'no', '|', m['found'], '|', round(m['bytes'] / 1e6), '|', m['mine'], '|', round(m['mine_bytes'] / 1e6), '|', m['rows'], '|', ' | '.join(f"{ms(F[f]['ms'])}, {F[f]['way']}" for f in 'ABC'), '|', ms(F['A without rank']['ms']), '|', ms(F['C without rank']['ms']), '|', ' | '.join(str(F[f]['blocks']) for f in 'ABC'), '|', F['C']['disk'])
    if PLACES:
        print('search | documents of the project and the time | MB today | rows | ms: ' + ' | '.join(opt.get('forms', 'AWK')) + ' | blocks, the same order | way of C | way of D')
        for m in big: F = m['forms']; print(m['n'], '|', m['mine'], '|', round(m['mine_bytes'] / 1e6), '|', m['rows'], '|', ' | '.join(ms(F[f].get('ms')) for f in opt.get('forms', 'AWK')), '|', ' | '.join(str(F[f].get('blocks')) for f in opt.get('forms', 'AWK')), '|', F['C']['way'], '|', F.get('D', {}).get('way'))
    passed('times')
if PLACES and 'made' not in opt.get('skip', '').split(','):
    last = max(r['as_of'] for r in want); most = psql("select project_key from public.artifacts where kind = 'doc' and project_key is not null group by 1 order by count(*) desc limit 1").strip()
    lines = lambda t: [x for x in psql(t).split('\n') if x]; n8 = int(opt.get('made', 8))
    common = lines("select w from (select unnest(most_common_elems::text::text[]) w, unnest(most_common_elem_freqs[:array_length(most_common_elems::text::text[], 1)]) f from pg_stats where schemaname = 'public' and tablename = 'document_search' and attname = 'search') x where w ~ '^[a-z]{3,}$' order by f desc limit 60")
    some = f"(select artifact_id, search from {TABLE} order by md5(artifact_id::text) limit {n8 * 4})"
    rare = lines(f"select w from {some} d cross join lateral (select lexeme w from unnest(d.search) where lexeme ~ '^[a-z]{{3,}}$' order by md5(lexeme) limit 1) x")
    pairs = lambda gap: lines(f"select w from {some} d cross join lateral (select a.lexeme || ' ' || b.lexeme w from unnest(d.search) a, unnest(a.positions) p, unnest(d.search) b where p + {gap} = any(b.positions) and a.lexeme ~ '^[a-z]{{3,}}$' and b.lexeme ~ '^[a-z]{{3,}}$' order by md5(a.lexeme || b.lexeme) limit 1) x"); near, apart = pairs(1), pairs(2)
    keys = lines(f"select issue_key from public.artifacts where kind = 'doc' and issue_key is not null group by 1 order by md5(issue_key) limit {n8}")
    names = [' '.join(re.findall(r'[A-Za-z]{3,}', x)[:2]) for x in lines(f"select name from public.artifacts where kind = 'doc' order by md5(name) limit {n8 * 3}")]; names = [x for x in dict.fromkeys(names) if ' ' in x][:n8]
    dice = random.Random(77); ask = collections.defaultdict(list)
    for i in range(n8):
        a, b = dice.sample(common, 2); c = rare[i % len(rare)]; d = near[i % len(near)]; x, y = d.split(' '); x2, y2 = apart[i % len(apart)].split(' ')
        ask['two words'] += [f'{a} {b}', f'{a} {c}']; ask['phrase that occurs'] += [f'"{d}"', f'"{d}" {a}']; ask['phrase of common words'] += [f'"{a} {b}"']; ask['word left out'] += [f'{a} -{b}', f'{x} -{y}']
        ask['phrase left out'] += [f'{x} -"{d}"', f'{a} {b} -"{d}"']; ask['either word'] += [f'{x} or {c}', f'"{d}" or {c}']; ask['phrase with a small word between'] += [f'"{x2} the {y2}"']
        if i < len(keys): ask['key'] += [keys[i], f'"{keys[i]}"', f'{keys[i]} {a}', f'{a} -{keys[i]}']
        if i < len(names): ask['words of a name'] += [names[i], f'"{names[i]}"', f'{names[i]} {a}']
    ask['only words left out'] += [f'-{common[0]}', f'{rare[0]} or -{common[0]}']
    if FINAL: long_ = lines("select u.lexeme from public.document_search d cross join lateral unnest(d.search) u where d.artifact_id = md5('z-large-16')::uuid order by octet_length(u.lexeme) desc limit 1")[0]; ask['the word of 2,046 bytes with 255 places'] = [long_, long_ + ' lantern', f'"{long_} {long_}"', f'{long_} -lantern', f'lantern -{long_}', f'{long_} or lantern']; print('THE LONG WORD has', len(long_.encode()), 'bytes and', psql(f"select count(*) || ' rows with ' || sum(cardinality(string_to_array(places, ','))) || ' places' from z_places.document_words where word = {q(long_)}").strip())
    if 'asks' in opt: ask.update(json.load(open(opt['asks'])))
    big_ = "(select d.search from public.document_search d join z_places.large_docs l using (artifact_id) where l.n in (1, 2, 12))"
    often = lines(f"select w from (select distinct u.lexeme w from {big_} d cross join lateral unnest(d.search) u where array_length(u.positions, 1) = 255 and u.lexeme ~ '^[a-z]{{3,}}$') x order by md5(w) limit 6")
    late = lines(f"select w from (select distinct u.lexeme w from {big_} d cross join lateral unnest(d.search) u where u.positions[1] = 16383 and u.lexeme ~ '^[a-z]{{3,}}$') x order by md5(w) limit 6")
    both = lines(f"select distinct on (d.n) a.w || ' ' || u.lexeme from (select row_number() over () n, search from {big_} y) d cross join lateral (select lexeme w, positions p from unnest(d.search) where lexeme ~ '^[a-z]{{3,}}$' and array_length(positions, 1) between 3 and 40 order by md5(lexeme) limit 3) a cross join lateral unnest(d.search) u where u.lexeme ~ '^[a-z]{{3,}}$' and u.positions && array(select (x + 1)::smallint from unnest(a.p) x where x < 16382) order by d.n, md5(a.w || u.lexeme)")
    if not often or not late: stop('the large documents have no word with 255 places or none that stands first at the last place')
    ask['large documents: a word with 255 places'] = often + [f'{often[0]} {often[-1]}', f'"{often[0]} {often[-1]}"', f'{often[0]} -{often[-1]}']
    ask['large documents: a word first at the last place'] = late + [f'{late[0]} {often[0]}', f'"{late[0]} {late[-1]}"', f'{often[0]} -{late[0]}', f'{late[0]} or {late[-1]}']
    ask['large documents: a phrase'] = [f'"{x}"' for x in both] + [f'"{x}" {often[0]}' for x in both]
    barred = json.loads(viewer); barred['sees'] = [k for k in barred['sees'] if k != most]; barred = json.dumps(barred)
    print('MADE SEARCHES: every project, one project, and every project for a reader who may not see the project with the most documents; each line: kind | asked | with a row | rows | each form as today | W with the first place of each word alone gives another answer')
    total = collections.Counter()
    for kind, texts in ask.items():
        n = collections.Counter()
        for text in dict.fromkeys(texts):
            for project, reader in (('', viewer), (most, viewer), ('', barred)):
                r = dict(query=text, target='/x?q=x' + ('&project=' + U.quote(project) if project else ''), as_of=last, viewer=reader, T=kind == 'only words left out')
                got = {f: psql(BEGIN + prepared(f, r, 'select m.id, m.created_at, m.r').replace(') m;', ') m order by m.r desc, m.created_at desc, m.id;') + f'execute z_d({args(r)[1]});\nrollback;\n', may=True) for f in 'A' + MORE + ('' if FINAL else 'Y') + ('Z' if BEHIND_N else '')}; got = trimmed(got)
                if BEHIND_N and got['A']: CONTROL_Z['made'] += 1; CONTROL_Z['made other'] += got['Z'] != got['A']
                if got['A'] is None: n['left out, over the limit'] += 1; continue
                n['asked'] += 1; rows_ = got['A'].count('\n'); n['with a row'] += rows_ > 0; n['rows'] += rows_; n['barred'] += reader is barred and rows_ > 0
                for f in MORE: n[f] += got[f] == got['A']
                n['Y'] += got.get('Y') != got['A']
        total += n; bad += any(n[f] != n['asked'] for f in MORE)
        print('MADE', kind, '|', n['asked'], '|', n['with a row'], '|', n['rows'], '|', ' '.join(f'{f} {n[f]}' for f in MORE), '|', n['Y'], '| over the limit', n['left out, over the limit'], flush=True)
    print('MADE, all |', total['asked'], '|', total['with a row'], '|', total['rows'], '|', ' '.join(f'{f} {total[f]}' for f in MORE), '|', total['Y'], '| for the barred reader with a row', total['barred']); passed('made searches')
    if BEHIND_N:
        print('CONTROL: the form that does not ask the version gives another answer in', CONTROL_Z['recorded other'], 'of', CONTROL_Z['recorded'], 'recorded and', CONTROL_Z['made other'], 'of', CONTROL_Z['made'], 'made searches that find a document')
        if not CONTROL_Z['recorded other'] + CONTROL_Z['made other']: stop('the control of the documents behind was not seen')
    if not (total['Y'] or FINAL) or not total['barred']: stop('the control was not seen, or no barred reader')
HELPED = 'set local max_parallel_workers_per_gather = 4;\nset local parallel_setup_cost = 0;\nset local parallel_tuple_cost = 0;\nset local min_parallel_table_scan_size = 0;\nset local min_parallel_index_scan_size = 0;\n'
def numbers(f, r):
    extra, f = (HELPED, f.removesuffix(', helped')) if f.endswith(', helped') else ('', f)
    got = psql(BEGIN + extra + prepared(f, r, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
    if got is None: return float(LIMIT) * 1000, None, 0, None
    plan = json.loads(got)[0]; return plan['Execution Time'], plan['Plan']['Shared Read Blocks'], sum(n.get('Workers Launched', 0) for n in nodes(plan['Plan'])), plan['Plan']['Shared Hit Blocks'] + plan['Plan']['Shared Read Blocks']
if EMPTY: psql('create schema if not exists z_places; create extension if not exists pg_buffercache schema z_places;')
def empty(): return EMPTY and psql("select * from z_places.pg_buffercache_evict_all();")
if opt.get('burst'):  # each recorded search two times and more: right after the memory was emptied, as the first of a burst, and after others of its five without that
    if not EMPTY: stop('a burst needs empty=yes')
    fives = [want[i:i + 5] for i in range(0, len(want), 5)]; mid = lambda v: f'middle {S.median(v):.0f}, p95 {sorted(v)[max(0, -(-len(v) * 95 // 100) - 1)]:.0f}, largest {max(v):.0f}' if v else 'none'
    print('BURSTS: the recorded searches at a past time that may find documents,', len(want), 'in', len(fives), 'groups. FIRST: the memory emptied right before it. LATER: after other searches of its group, the memory not emptied')
    for f in opt.get('forms', 'CWK'):
        seen = {'first': {}, 'later': {}}
        for g in fives:
            empty(); seen['first'][g[0]['n']] = numbers(f, g[0])
            for r in g[1:]: seen['later'][r['n']] = numbers(f, r)
            if len(g) > 1: seen['later'][g[0]['n']] = numbers(f, g[0])
            for r in g[1:]: empty(); seen['first'][r['n']] = numbers(f, r)
        for when, got in seen.items():
            done = {n: x for n, x in got.items() if x[0] is not None}; print(f"  {f} {when.upper()}: {len(got)} searches, over the limit {len(got) - len(done)} | ms: {mid([x[0] for x in done.values()])} | blocks: {mid([x[3] or 0 for x in done.values()])} | of these from disk: {mid([x[1] or 0 for x in done.values()])} | over 1,000 ms in {sum(x[0] > 1000 for x in done.values())}")
            out.write(json.dumps(dict(burst=f, when=when, got={str(n): x for n, x in got.items()})) + '\n'); out.flush()
        passed('burst of ' + f)
if 'lanes' in opt.get('skip', '').split(','): reasons(); sys.exit(1 if bad else 0)
print('PROCESSOR. helped = four helpers allowed and their cost set to nothing.', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('max_parallel_workers', 'max_worker_processes')").strip())
words = psql("select w from (select unnest(most_common_elems::text::text[]) w, unnest(most_common_elem_freqs[:array_length(most_common_elems::text::text[], 1)]) f from pg_stats where schemaname = 'public' and tablename = 'document_search' and attname = 'search') x where w ~ '^[a-z]{3,}$' order by f desc limit 60").split(); last = max(r['as_of'] for r in want)
def sized(text, project='', phrase=False):
    r = dict(query=f'"{text}"' if phrase else text, target='/x?q=x' + ('&project=' + project if project else ''), as_of=last, n='made'); got = psql(BEGIN + f"set local enable_seqscan = off;\nselect count(*), coalesce(sum(s), 0) from (select pg_column_size(v.search) s from {TABLE} v join public.artifacts a on a.id = v.artifact_id where a.kind = 'doc' and v.created_at <= '{last}'" + (f" and a.project_key = {q(project)}" if project else '') + f" and v.search @@ (select websearch_to_tsquery('english', {q(text)})) offset 0) x;\nrollback;\n").split('\t')
    return int(got[0]), int(got[1]), r
pick = random.Random(7377); pool = [w for w in words] + [' '.join(pick.sample(words, 2)) for _ in range(140)] if len(words) > 5 else []
pool = [x for x in map(sized, dict.fromkeys(pool)) if x[0]]; most = psql("select project_key from public.artifacts where kind = 'doc' group by 1 order by count(*) desc limit 1").strip(); phrased = [x for x in (sized(t, most, True) for t in dict.fromkeys(pick.sample(words, 2)[0] + ' ' + pick.sample(words, 1)[0] for _ in range(120))) if x[0]] if len(words) > 5 else []; print('made searches from the', len(words), 'commonest words here:', len(pool), ', documents', min((x[0] for x in pool), default=0), 'to', max((x[0] for x in pool), default=0)); passed('sizes')
def bytable(f, r):
    got = psql(BEGIN + 'set local max_parallel_workers_per_gather = 0;\n' + prepared(f, r, COUNTED) + f"""execute z_d({args(r)[1]});
select coalesce(o.relname, 'outside part of ' || (select b.relname from pg_class b where b.reltoastrelid = coalesce(x.indrelid, c.oid))), pg_stat_get_xact_blocks_fetched(c.oid) from pg_class c left join pg_index x on x.indexrelid = c.oid left join pg_class t on t.oid = coalesce(x.indrelid, c.oid) left join pg_class o on o.oid = c.oid and t.relkind <> 't' where pg_stat_get_xact_blocks_fetched(c.oid) > 20 and c.relnamespace <> 'pg_catalog'::regnamespace order by 2 desc limit 8;
rollback;
""", may=True)
    return 'over the limit' if got is None else ', '.join(' '.join(l.split('\t')) for l in got.strip().split('\n')[1:])
for f in 'AC' if 'forms' not in opt else '':
    r = dict(query='-' + words[0], target='/x?q=x', as_of=last, n='made'); w = way(planned(f, r, '')); got = [numbers(f, r) for _ in range(2)]
    print(f"ONE EXCLUSION ALONE, {f}: {w[0]}, estimate {w[1]}, cost {w[2]:.0f} | {ms(got[1][0])} ms, blocks {((planned(f, r, 'analyze, buffers, timing off, ') or {}).get('Plan') or {}).get('Shared Hit Blocks')}, helpers {got[1][2]}", flush=True)
GROUPS = {}
def rares():
    share = psql("select least(100, 100.0 * 3000 / greatest(1, pg_relation_size('z_places.document_words') / 8192))").strip()
    few = psql(f"select x.word from (select distinct word from z_places.document_words tablesample system ({share}) repeatable (7377) where word ~ '^[a-z0-9]{{4,20}}$') x cross join lateral (select count(distinct y.no) as c from (select no from z_places.document_words w where w.word = x.word limit 11) y) z where z.c between 1 and 10 and plainto_tsquery('english', x.word)::text = quote_literal(x.word) order by md5(x.word) limit 30").split()
    return [x for x in map(sized, few) if 1 <= x[0] <= 10]
def shape(f, r):
    plan = planned(f, r, 'analyze, buffers, timing off, ')
    return 'over the limit' if plan is None else ' > '.join(f"{n['Node Type']}{' ' + n['Relation Name'] if 'Relation Name' in n else ''}{' ' + n['Index Name'] if 'Index Name' in n else ''}{' ' + n['Function Name'] if 'Function Name' in n else ''} {n['Plan Rows']}/{round(n['Actual Rows'])}{'x' + str(n['Actual Loops']) if n['Actual Loops'] > 1 else ''}" for n in nodes(plan['Plan']) if n['Node Type'] in ('Function Scan', 'Hash Join', 'Nested Loop', 'Merge Join', 'Seq Scan', 'Index Scan', 'Index Only Scan', 'Bitmap Heap Scan') and not n.get('Relation Name') in ('projects', 'events', 'schema_migrations'))[:1500]
for aim, sort, made_ in [(int(x), k, v) for x in opt.get('aims', '7350,12000,21000').split(',') for k, v in (('words alone, every project', pool), ('a phrase, one project', phrased))] + ([(5, 'a rare word, every project', rares())] if FINAL else []):
    five = sorted(made_, key=lambda x: abs(x[0] - aim))[:5]
    if len(five) < 5: print('NO FIVE SEARCHES for', aim, sort); continue
    GROUPS[sort] = [x[2] for x in five]; docs_, mb = S.mean(x[0] for x in five), S.mean(x[1] for x in five) / 1e6
    print(f"AIM {aim}, {sort}: five searches with", ', '.join(f"{x[0]} documents {x[1] / 1e6:.0f} MB" for x in five))
    if FINAL:
        for f in opt.get('forms', 'AVFHG'): print(f'  PLAN {f}, nodes with the rows expected and found:', shape(f, five[0][2]), flush=True)
    for f in opt.get('forms', 'ACO' + MORE): print(f'  BLOCKS BY TABLE, the first of them, {f}, no helpers:', bytable(f, five[0][2]))
    for f in tuple(opt['forms']) if 'forms' in opt else ('A', 'C', 'O', 'C without rank', 'C, helped', 'O, helped') + tuple(MORE):
        alone, beside, disk, helpers, blocks, single = [], [], [], [], [], []
        def go(r, into, count=True):
            x = numbers(f, r)
            if count: into.append(x[0]); disk.append(x[1]); helpers.append(x[2]); blocks.append(x[3]); single.append(x[1] if into is alone else None)
        for x in five: go(x[2], alone, False)
        for _ in range(int(opt.get('five', 6))):
            for x in five: empty(); go(x[2], alone)
            empty()
            T = [threading.Thread(target=go, args=(x[2], beside)) for x in five]; [t.start() for t in T]; [t.join() for t in T]
        one = S.median(alone); print(f"  {f}: alone middle {ms(one)} ms, largest {ms(max(alone))} | five at once middle {ms(S.median(beside))} ms, largest {ms(max(beside))} | alone, per 1,000 documents {one / docs_ * 1000:.1f} ms, per MB {one / mb:.2f} ms | helpers in the middle {S.median(helpers):.0f} | blocks in the middle {S.median(b or 0 for b in blocks):.0f} | from disk: alone in the middle {S.median(x for x in single if x is not None):.0f}, at most {max(d or 0 for d in disk)}{' | the memory emptied before each search and before each five' if EMPTY else ''}")
        out.write(json.dumps(dict(form=f, aim=aim, sort=sort, sizes=[x[:2] for x in five], alone=alone, five=beside, helpers=helpers)) + '\n'); out.flush()
passed('processor')
def five_at_once(f, asked, rounds):
    alone, beside = [], []
    for r in asked: numbers(f, r)
    for _ in range(rounds):
        for r in asked: alone.append(numbers(f, r))
        got = []; T = [threading.Thread(target=lambda r=r: got.append(numbers(f, r))) for r in asked]; [t.start() for t in T]; [t.join() for t in T]; beside += got
    return f"{f}: alone middle {S.median(x[0] for x in alone):.0f} ms, largest {max(x[0] for x in alone):.0f} | five at once middle {S.median(x[0] for x in beside):.0f} ms, largest {max(x[0] for x in beside):.0f} | blocks in the middle {S.median(x[3] or 0 for x in alone):.0f}"
def wholelist(f, r): return psql(BEGIN + prepared(f, r, 'select m.id, m.created_at, m.r').replace(') m;', ') m order by m.r desc, m.created_at desc, m.id;') + f'execute z_d({args(r)[1]});\nrollback;\n', may=True)
def listed(f, r): return trimmed({f: wholelist(f, r)})[f]
if 'then' in opt: exec(compile(open(os.path.join(HERE, opt['then'])).read(), opt['then'], 'exec'))
if PLACES and 'missing' in opt:
    if LISTS: y = sorted((m for m in made if m['rows']), key=lambda m: m['mine']); k = max(0, len(y) // 2 - 2); GROUPS['recorded searches of middle size'] = [byn[m['n']] for m in y[k:k + 5]]
    SETS = [('nothing', 'false')] + [(f'{k} MB, {how}', c) for k, one_, most_ in (('0.3', 11, 314573), ('1', 1, 1048576), ('3', 12, 3145728)) for how, c in (('one document', f'large and n = {100000 + one_}'), ('small documents', f'not large and bytes_so_far <= {most_}'))] + [('ten documents of 1 MB', 'large and n between 100001 and 100010')]
    for name, where in SETS:
        psql(f'truncate z_places.owed; insert into z_places.owed select artifact_id, version, project_key, issue_key, created_at, is_doc, markdown, search from z_places.missing where {where}; vacuum (analyze) z_places.owed;')
        have = psql("select count(*) || ' documents, ' || coalesce(sum(octet_length(markdown)), 0) / 1024 || ' kB' from z_places.owed").strip(); took = []
        for _ in range(3): plan = json.loads(psql("explain (analyze, buffers, timing off, format json) select sum(length(public.search_vector('', public.search_document_text(markdown)))) from z_places.owed"))[0]; took.append(plan['Execution Time'])
        print(f'OWED {name}: {have}; making their words alone, in one process: {S.median(took):.0f} ms', flush=True)
        for sort, asked in GROUPS.items():
            for f in ('W, words stored', 'W, words made', 'K, words made'):
                differs = [i for i, r in enumerate(asked) if listed(f, r) != listed('A', r)]; bad += bool(differs)
                print(f'  {sort} | {five_at_once(f, asked, int(opt["missing"]))} | rows, ranks and order as today in {len(asked) - len(differs)} of {len(asked)}', flush=True)
    psql('truncate z_places.owed; vacuum (analyze) z_places.owed;'); passed('owed documents')
if PLACES and 'stale' in opt:
    for stale in [int(x) for x in opt['stale'].split(',')]:
        psql(f"""create table if not exists z_places.replaced (old_no int primary key, new_no int, artifact_id uuid);
insert into z_places.replaced select no, nextval('z_places.next_no'), artifact_id from (select no, artifact_id from z_places.numbers where present and is_doc and artifact_id not in (select artifact_id from z_places.replaced) order by md5(artifact_id::text || 'stale') limit {stale} - (select count(*) from z_places.replaced)) x;
with was as (update z_places.numbers n set present = false from z_places.replaced r where n.no = r.old_no and n.present returning n.*, r.new_no) select count(*) from was;
insert into z_places.numbers (no, artifact_id, version, project_key, issue_key, created_at, is_doc, present) select r.new_no, n.artifact_id, n.version, n.project_key, n.issue_key, n.created_at, n.is_doc, true from z_places.replaced r join z_places.numbers n on n.no = r.old_no where not exists (select from z_places.numbers x where x.no = r.new_no);
create temp table have_words as select distinct no from z_places.words where no >= (select min(new_no) from z_places.replaced); create temp table have_parts as select distinct no from z_places.parts where no >= (select min(new_no) from z_places.replaced);
create temp table fresh as select r.new_no as no, u.lexeme collate "C" as word, (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions, u.weights) with ordinality p(at, weight, n)) as places from z_places.replaced r join public.document_search d using (artifact_id) cross join lateral unnest(d.search) u where r.new_no not in (select no from have_words) or r.new_no not in (select no from have_parts);
insert into z_places.words select word, no, coalesce(places, '') from fresh where no not in (select no from have_words) order by word, no;
insert into z_places.parts select part, no, piece, string_agg(z_places.piece(word, places), ' ')::tsvector from (select (hashtext(word) & 127)::smallint as part, no, word, coalesce(places, '') as places, (sum(octet_length(word) + octet_length(coalesce(places, '')) + 8) over (partition by no, hashtext(word) & 127 order by word) / 1200)::smallint as piece from fresh where no not in (select no from have_parts)) x group by part, no, piece order by part, no;
drop table fresh, have_words, have_parts;
vacuum (analyze) z_places.words; vacuum (analyze) z_places.parts; vacuum (analyze) z_places.numbers;""")
        newer()
        print(f'REPLACED {stale}: numbers that are not the present ones', psql('select count(*) from z_places.numbers where not present').strip(), flush=True)
        for sort, asked in GROUPS.items():
            for f in MORE: differs = [i for i, r in enumerate(asked) if (lambda g: g[f] != g['A'])(trimmed({x: wholelist(x, r) for x in ('A', f)}))]; bad += bool(differs); print(f'  {sort} | {five_at_once(f, asked, int(opt.get("missing", 3)))} | rows, ranks and order as today in {len(asked) - len(differs)} of {len(asked)}', flush=True)
    reasons()
    passed('replaced versions')
if LISTS and not any(m['rows'] for m in made): stop('no search has a row')
if LISTS and not any(m['control'] for m in made): stop('the control was not seen')
sys.exit(1 if bad else 0)
