"""words-hits.py: run by words2.py (early=words-hits.py, so that none of its own measurements run; this script ends the run), after words-fill.py and log-today.py table=filled. The new form of the function: today's index finds the documents that hold the words of a question, and the rows of words are read for these documents alone.
Made words go into the table that was filled document by document, and into a copy of the documents of its own, so that as many documents hold them, and as many hold all words of one question, as made-words.json says for each of 58 searches: number of words, documents over all words, of the rarest word, with all words, that match, whether two of the words are a phrase. They are counted again here. A made search names no project, so every document that holds its words is read: the harder case. With projects=list each takes the project of a recorded search.
W: the function as its author builds it (search-by-question-two-lists.sql): the documents first as one list, then their rows by two lists in one scan, with the project and the time asked for inside; it has no working memory of its own, so it gets the 64 MB of the search's statement. V: the same over an empty table of words, no document has its rows yet. H: the same while half of the documents have their rows. P: the function of pull request 21899. B: today's form. Five at once.
what=groups: before these, the index sorted by groups of documents, ((no / g), word, no) include (places), for g of groups=, built at 70 of 100 full; the function names the group beside the number (K, Y: the first and the second g), and the planner cannot take the other index. Rule: at most 1.3 times as slow as with (word, no).
V and H run while production fills the table. Rule: at most 15 of 100 slower than today's form, and the same answers.
Rule of the architect, fixed before the numbers: 95 of 100 within 1 s and 99 of 100 within 2.5 s from emptied memory, and the same answers as today's form. Searches with a phrase and without are told apart; very common words alone, joined by OR and with a rare word have times of their own."""
import random, datetime
bad = 0
def wholelist(f, r): return psql(BEGIN + prepared(f, r, 'select m.id, m.created_at, m.r').replace(') m;', ') m order by m.r desc, m.created_at desc, m.id;') + f'execute z_d({args(r)[1]});\nrollback;\n', may=True)
SMALL = opt.get('small') == 'yes'; NEW = opt.get('load', 'F'); PER = int(opt.get('passes', 3)); chosen = {}
when_ = lambda t: datetime.datetime.fromisoformat(t.replace('Z', '+00:00')); MOMENT = when_(opt.get('moment', '2026-11-24T13:41:25.812227Z')); age_ = lambda r: (MOMENT - when_(r['as_of'])).total_seconds(); at_ = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]
for r in want: chosen.setdefault((r['query'], r['target'], r['as_of']), r)
listed_ = list(chosen.values()); random.Random(7377).shuffle(listed_)
for r in listed_: r['T'] = psql(BEGIN + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect querytree(q.tsq) = 'T' from q;\nexecute z_d({args(r)[1]});\nrollback;\n").strip() == 't'
young_ = [r for r in listed_ if age_(r) < 86400 and not r['T']]
if not young_: stop('no recorded search asks less than a day back')
where_ = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'").strip()
if not where_: psql('create extension pg_buffercache schema z_places;'); where_ = 'z_places'
if psql('show debug_io_direct').strip() != 'data' and not SMALL: stop('the reads are not direct, so the machine would keep the pages')
# LEFT BY A TRIAL that was ended: an index kept away from the planner, and indexes by groups
left_ = psql("select indexrelid::regclass::text from pg_index where indrelid = 'z_places.words_filled'::regclass and (not indisvalid or indexrelid::regclass::text like '%words_filled_g%')").split()
psql("update pg_index set indisvalid = true where indexrelid = 'z_places.words_filled_word'::regclass and not indisvalid;" + ''.join(f'drop index {n};' for n in left_ if '_g' in n)); print('LEFT BY A TRIAL THAT WAS ENDED, put right:', ' '.join(left_) or 'nothing', '| indexes of the rows now:', psql("select string_agg(indexrelid::regclass::text || case when indisvalid then '' else ' NOT VALID' end, ', ') from pg_index where indrelid = 'z_places.words_filled'::regclass").strip(), flush=True)
# THE MADE WORDS
UNIT_ = 1048576; every_ = int(psql('select count(*) from z_places.documents_filled').strip()); made_ = json.load(open(os.path.join(HERE, 'made-words.json'))); share_ = every_ / 159130 if SMALL else 1; W_ = []; S_ = []
if psql('select count(*) from z_places.documents_filled where words_version is distinct from number').strip() != '0': stop('a document is behind its rows')
for i, (w, total_, rare_, all_, match_, phrase_) in enumerate(made_, 1):
    total_, rare_, all_, match_ = (x * share_ for x in (total_, rare_, all_, match_)); thr = lambda x: max(0, min(UNIT_, round(x / every_ * UNIT_))); rest = (total_ - rare_) / (w - 1) if w > 1 else 0
    for j in range(1, w + 1):
        low, p_ = (thr(rare_), 0) if j == 1 else (thr(rare_), thr(max(0, rest - all_) * every_ / max(1, every_ - rare_))) if j == w else (thr(all_), thr(max(0, rest - all_) * every_ / max(1, every_ - all_)))
        W_.append((i, j, f'zqk{i}x{j}', thr(rare_ if j == 1 else all_), low, p_, thr(match_), bool(phrase_)))
    names = [f'zqk{i}x{j}' for j in range(1, w + 1)]; S_.append(dict(i=i, query=' '.join([f'"{names[0]} {names[1]}"', *names[2:]] if phrase_ else names), words=w, phrase=bool(phrase_), total=total_, all=all_, match=match_))
for n, part in enumerate((.82, .80, .76, .72, .003, .003, .003, .003), 1): W_.append((900 + n, 1, f'zqk{900 + n}x1', round(part * UNIT_), UNIT_, 0, 0, False))
c_ = lambda n: f'zqk{900 + n}x1'; C_ = [dict(query=x, sort=s) for s, v in (('one common word', [c_(1), c_(2), c_(3), c_(4)]), ('two joined by OR', [f'{c_(a)} OR {c_(b)}' for a, b in ((1, 2), (2, 3), (3, 4), (1, 4))]), ('two that both must be there', [f'{c_(a)} {c_(b)}' for a, b in ((1, 2), (3, 4))]), ('one with a rare word', [f'{c_(a)} {c_(a + 4)}' for a in (1, 2, 3, 4)])) for x in v]
t_ = time.time(); put = ', '.join(f"({i}, {j}, '{w}', {a}, {b}, {p_}, {m}, {'true' if f else 'false'})" for i, j, w, a, b, p_, m, f in W_)
BUILD_ = psql("select to_regclass('z_places.documents_made') is null").strip() == 't' or opt.get('made') == 'new'
if BUILD_:
    psql(f"""delete from z_places.words_filled where word >= 'zqk' and word < 'zql'; drop table if exists z_places.documents_made, z_places.made, z_places.donors, z_places.made_rows;
create table z_places.made (i int, j int, word text, upto int, low int, p int, matched int, phrase boolean); insert into z_places.made values {put};
create table z_places.donors as select (row_number() over (order by h) - 1)::int as id, places from (select string_to_array(w.places, ',')::int[] as places, hashtextextended(w.word || w.no, 7377) as h from z_places.words_filled w where w.no <= 20000 and w.places ~ '^[0-9,]+$' and w.word in (select word from z_places.words_filled where no <= 20000 group by word order by count(*) desc limit 20)) x where places[array_length(places, 1)] < 16000 order by h limit 4096;
create unique index on z_places.donors (id) include (places); analyze z_places.donors; analyze z_places.made;""")
    donors_ = int(psql('select count(*) from z_places.donors').strip()); H = lambda seed: f"(hashint8extended(d.no, {seed}) & {UNIT_ - 1})"
    psql(f"""set max_parallel_workers_per_gather = 8; set parallel_setup_cost = 0; set parallel_tuple_cost = 0; set min_parallel_table_scan_size = 0; set work_mem = '1GB';
create table z_places.made_rows as select y.no, y.word, case when y.phrase and y.j = 2 and y.x < y.upto then (select coalesce(nullif(array(select distinct g from (select g from unnest(o.places) g where g - 1 <> all (f.places) union all select f.places[1] + 1 where y.x < y.matched) u(g) order by g), '{{}}'), array[16300])) else o.places end as places
  from (select d.no, m.*, {H('m.i * 1000')} as x, {H('m.i * 1000 + m.j')} as own from (select words_no::bigint as no from z_places.documents_filled where pg_column_size(search) < 400000) d cross join z_places.made m) y
  join z_places.donors o on o.id = (hashint8extended(y.no, y.i * 1000 + y.j + 500) & 1048575) % {donors_} join z_places.donors f on f.id = (hashint8extended(y.no, y.i * 1000 + 501) & 1048575) % {donors_}
 where y.x < y.upto or (y.x >= y.low and y.own < y.p);
set maintenance_work_mem = '4GB'; set max_parallel_maintenance_workers = 8; create table z_places.documents_made (like z_places.documents_filled including defaults including storage including generated);""")
    cols_ = psql("select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute where attrelid = 'z_places.documents_filled'::regclass and attnum > 0 and not attisdropped").strip()
    psql(f"""set max_parallel_workers_per_gather = 8; set work_mem = '1GB'; set maintenance_work_mem = '4GB'; set max_parallel_maintenance_workers = 8;
insert into z_places.documents_made ({cols_}) select {', '.join('case when m.more is null then d.search else (d.search::text || m.more)::tsvector end' if c == 'search' else 'd.' + c for c in cols_.split(', '))} from z_places.documents_filled d left join (select no, string_agg(' ' || word || ':' || array_to_string(places, ','), '') as more from z_places.made_rows group by no) m on m.no = d.words_no order by d.words_no;
alter table z_places.documents_made add primary key (artifact_id); create index documents_made_words on z_places.documents_made using gin (search);
insert into z_places.words_filled (word, no, places) select r.word, r.no::int, array_to_string(r.places[s:s + 63], ',') from z_places.made_rows r cross join lateral generate_series(1, array_length(r.places, 1), 64) s order by r.no, r.word, s;
vacuum (analyze) z_places.words_filled; vacuum (analyze) z_places.documents_made; drop table z_places.made_rows;""")
donors_ = int(psql('select count(*) from z_places.donors').strip())
print(f"MADE WORDS{chr(32) if BUILD_ else ' (from an earlier run)'}: {len(W_)} words in {time.time() - t_:.0f} s, {psql(chr(39).join(('select count(*) from z_places.words_filled where word >= ', 'zqk', ' and word < ', 'zql', ''))).strip()} rows, places from {donors_} real rows | the index of the filled table now {psql(chr(39).join(('select pg_size_pretty(pg_indexes_size(', 'z_places.words_filled', '::regclass))'))).strip()}", flush=True)
differ_ = psql("""with s as (select words_no as no, search from z_places.documents_made where words_no % 97 = 5), h as (select w.no, count(*) as n, sum(hashtextextended(w.word || chr(1) || w.places, 7377)::numeric) as s from z_places.words_filled w where w.no % 97 = 5 and w.word >= 'zqk' and w.word < 'zql' group by w.no),
 v as (select s.no, count(*) as n, sum(hashtextextended(u.lexeme || chr(1) || array_to_string(u.positions[g:g + 63], ','), 7377)::numeric) as s from s cross join lateral unnest(s.search) u cross join lateral generate_series(1, array_length(u.positions, 1), 64) g where u.lexeme like 'zqk%' group by s.no)
 select count(*) filter (where h.s is distinct from v.s or h.n is distinct from v.n), count(*) from h full join v using (no);""").split()
print('THE ROWS of the made words and the words of the documents: differ', differ_[0], 'of', differ_[1], 'documents looked at', flush=True)
if differ_[0] != '0' or differ_[1] == '0': stop('the rows are not those of the documents')
# THE FORMS
RULE_ = re.sub(r'\bd\.', 'h.', RULE); src_ = open(os.path.join(HERE, 'search-by-question.sql')).read()
for a, b in (('function document_words_of(', 'function z_places.document_words_of('), ('public.document_search h', 'z_places.documents_made h'), ('public.document_words w', 'z_places.words_filled w'), ('-- the rule that shows a document to a request stands here', 'and ' + RULE_)):
    if src_.count(a) != 1: stop('search-by-question.sql is another: ' + a)
    src_ = src_.replace(a, b)
two_ = open(os.path.join(HERE, 'search-by-question-two-lists.sql')).read()
for a, b in (('public.dispatch_document_words_trial(words text[]', 'z_places.document_words_asked(words text[]'), ('public.document_search t', 'z_places.documents_made t'), ('public.document_words w', 'z_places.words_filled w'), ('and t.created_at <= saved_until', 'and t.created_at <= saved_until and ' + re.sub(r'\bd\.', 't.', RULE)), ("set work_mem = '16MB'", "set work_mem = '@MEM@'")):
    if two_.count(a) != 1: stop('search-by-question-two-lists.sql is another: ' + a)
    two_ = two_.replace(a, b)
two_ = two_.replace("set work_mem = '@MEM@'\n", ''); assert '@MEM@' not in two_; READY_, LATE_ = 't.words_version = t.number', 't.words_version is distinct from t.number'; HALF_ = int(psql('select percentile_disc(0.5) within group (order by words_no) from z_places.documents_made').strip()); GROUPS_ = [int(g) for g in opt.get('groups', '16,64').split(',')] if opt.get('what') == 'groups' else []
if two_.count(READY_) != 1 or two_.count(LATE_) != 1 or two_.count('where w.word = any(words)') != 1: stop('the function is another')
def kind_(name, ready=None, words=None, group=None):
    t = two_.replace('document_words_asked', 'document_words_asked_' + name)
    if ready: t = t.replace(READY_, ready).replace(LATE_, f'({ready}) is not true')
    if words: assert t.count('z_places.words_filled') == 1; t = t.replace('z_places.words_filled', words)
    if group: t = t.replace('where w.word = any(words)', f'where w.no / {group} = any(array(select distinct hits.no / {group} from hits where hits.no is not null)) and w.word = any(words)')
    return t
psql('drop table if exists z_places.words_empty; create table z_places.words_empty (like z_places.words_filled including defaults); create index on z_places.words_empty (word, no) include (places); vacuum (analyze) z_places.words_empty;')
k_ = kind_('w') + kind_('n', ready='t.number < 0', words='z_places.words_empty') + kind_('h', ready=f'{READY_} and t.words_no <= {HALF_}') + ''.join(kind_(f'g{g}', group=g) for g in GROUPS_)
p__ = open(os.path.join(HERE, 'words-own.sql')).read()
for a, b in (('public.dispatch_document_words(', 'z_places.dispatch_document_words('), ('public.document_search ', 'z_places.documents_made '), ('public.document_words ', 'z_places.words_filled ')):
    if p__.count(a) != 1: stop('words-own.sql is another: ' + a)
    p__ = p__.replace(a, b)
if psql("select count(*) from pg_roles where rolname = 'dispatch_app'").strip() != '1': psql('create role dispatch_app nologin; grant usage on schema public to dispatch_app; grant select on all tables in schema public to dispatch_app; grant execute on all functions in schema public to dispatch_app;'); print('THE ROLE dispatch_app was made here', flush=True)
psql('drop function if exists z_places.document_words_of(text[], tsquery);  drop function if exists z_places.dispatch_document_words(text[]);' + src_ + k_ + p__ + 'grant usage on schema z_places to dispatch_app; grant select on all tables in schema z_places to dispatch_app; grant execute on all functions in schema z_places to dispatch_app;')
LOOSE_ = "(select regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery from q)"
MEM_ = {'W': 'w', 'V': 'n', 'H': 'h'}; GROUP_ = dict(zip('KYFZ', GROUPS_)); MEM_.update({f: f'g{g}' for f, g in GROUP_.items()})
for f, m in MEM_.items(): FORM[f] = final(f"select * from z_places.document_words_asked_{m}({ASK}, {LOOSE_}, $2, '@CUT@'::timestamptz)")
FORM['P'] = final(f'select * from z_places.dispatch_document_words({ASK})')
n_ = FORM['B'].count('z_places.documents '); FORM['B'] = FORM['B'].replace('z_places.documents ', 'z_places.documents_made '); FORM['C'] = FORM['C'].replace('z_places.documents ', 'z_places.documents_made ')
for f in [*MEM_, 'P']: n_ = min(n_, FORM[f].count('z_places.documents ')); FORM[f] = FORM[f].replace('z_places.documents ', 'z_places.documents_made ')
if n_ < 1 or 'z_places.documents ' in ''.join(FORM[f] for f in ['B', 'C', 'P', *MEM_]): stop('a form reads the other copy of the documents')
NAMES_ = {'W': 'the function, 64 MB', 'V': 'the function over an empty table', 'H': 'the function over a half-filled table', 'P': 'the function of 21899', 'B': "today's form"}; NAMES_.update({f: f'the function, index by groups of {g}' for f, g in GROUP_.items()})
BEGIN += "set local dispatch.viewer_open = 'true';\nset local dispatch.viewer_person = 'alice';\nset local role dispatch_app;\n"
# THE SEARCHES
import urllib.parse as U_
def made_search(x, n, like, project): t = dict(q=x['query']); t.update(dict(project=args(like)[0]) if project and args(like)[0] else {}); return dict(x, target='/x?' + U_.urlencode(t), as_of=like['as_of'], n=n, kinds='all', T=False)
LIST_ = {'no project': [made_search(x, f"m{x['i']}", young_[k % len(young_)], False) for k, x in enumerate(S_)], 'the projects of the list': [made_search(x, f"p{x['i']}", young_[k % len(young_)], True) for k, x in enumerate(S_)]}; COMMON_ = [made_search(x, f'c{k}', young_[0], False) for k, x in enumerate(C_)]
psql('set max_parallel_workers_per_gather = 8;'); loose_ = lambda x: f"regexp_replace(querytree(websearch_to_tsquery('english', {q(x['query'])})), '<[0-9]*-?>', '&', 'g')::tsquery"
got_ = [[int(v) for v in l.split('\t')] for l in psql(''.join(f"select (select count(*) from z_places.documents_made where search @@ {loose_(x)}), (select count(*) from z_places.documents_made where search @@ {loose_(x)} and search @@ websearch_to_tsquery('english', {q(x['query'])})), (select count(*) from z_places.words_filled where word = any (tsvector_to_array(to_tsvector('english', {q(x['query'])}))) and places !~ '^$' and no is not null);\n" for x in S_)).splitlines()]
for x, (a, m, s) in zip(S_, got_): x.update(has_all=a, has_match=m, has_rows=s)
far_ = [x['i'] for x in S_ if abs(x['has_all'] - x['all']) > max(25, .05 * x['all'], 4.5 * x['all'] ** .5)]; off_ = [f"{x['i']}: {x['has_all']} for {x['all']:.0f}" for x in S_ if abs(x['has_all'] - x['all']) > max(25, .05 * x['all'])]; told_ = lambda v: f"{at_(v, .5):,.0f} / {at_(v, .95):,.0f} / {at_(v, .99):,.0f}"
for name, some in (('all', S_), ('with a phrase', [x for x in S_ if x['phrase']]), ('without', [x for x in S_ if not x['phrase']])): print(f"REACHED, {name} ({len(some)}), middle / 95 / 99: documents with all words x words {told_([x['has_all'] * x['words'] for x in some])}, aimed at {told_([x['all'] * x['words'] for x in some])} | matches x words {told_([x['has_match'] * x['words'] for x in some])}, aimed at {told_([x['match'] * x['words'] for x in some])} | rows over all words {told_([x['has_rows'] for x in some])}, documents aimed at {told_([x['total'] for x in some])}", flush=True)
print(f"MORE THAN 25 DOCUMENTS AND 5 % from their number: {'; '.join(off_) or 'none'} | further than chance allows (4.5 times the square root): {len(far_)}", flush=True)
if len(far_) > 2 and not SMALL: stop(f'{len(far_)} searches are further from their number than chance allows')
print('COMMON WORDS are in', ' '.join(f"{int(v) / every_:.3f}" for v in psql(''.join(f"select count(distinct no) from z_places.words_filled where word = '{c_(n)}';" for n in range(1, 9))).split()), 'of the documents', flush=True)
# THE PASSES
held_ = collections.defaultdict(list)
def emptied():
    psql('checkpoint;'); psql(f"select {where_}.pg_buffercache_evict_all();"); return int(psql(f"select count(*) from {where_}.pg_buffercache where relfilenode is not null and reldatabase = (select oid from pg_database where datname = current_database())").strip())
def run_(f, asked, name, cold=True, counts=True):
    left = emptied() if cold else None; todo = list(enumerate(asked)); got = {}; lock = threading.Lock()
    def one_():
        while True:
            with lock:
                if not todo: return
                i, r = todo.pop(0)
            x = psql(BEGIN + prepared(f, r, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
            if x is None: got[i] = dict(ms=float(LIMIT) * 1000, disk=None, blocks=None); continue
            x = json.loads(x)[0]; top = x['Plan']; got[i] = dict(ms=x['Planning Time'] + x['Execution Time'], disk=top['Shared Read Blocks'], blocks=top['Shared Hit Blocks'] + top['Shared Read Blocks'])
    T = [threading.Thread(target=one_) for _ in range(5)]; [t.start() for t in T]; [t.join() for t in T]
    if len(got) != len(asked): stop('a search failed')
    if not counts: return
    held_[name, f, cold].append(got); k = len(held_[name, f, cold])
    for i, x in got.items(): out.write(json.dumps(dict(kind='hits', group=name, form=f, cold=cold, turn=k, n=asked[i]['n'], words=asked[i].get('words'), phrase=asked[i].get('phrase'), **x)) + '\n')
    out.flush(); v = [x['ms'] for x in got.values()]; print(f"HITS {name} | {f} pass {k}, {'emptied before it, ' + str(left) + ' blocks left' if cold else 'in memory'}: middle {at_(v, .5):.0f} ms, 95 of 100 within {at_(v, .95):.0f}, 99 within {at_(v, .99):.0f}, largest {max(v):.0f}", flush=True)
def verdict_(name, asked, cold):
    for f in dict.fromkeys(k[1] for k in held_ if k[0] == name and k[2] == cold):
        t = held_[name, f, cold]; m = [S.median(x[i]['ms'] for x in t) for i in range(len(asked))]; disk = [S.median(x[i]['disk'] or 0 for x in t) for i in range(len(asked))]; blocks = [S.median(x[i]['blocks'] or 0 for x in t) for i in range(len(asked))]; cut_ = sum(x[i]['disk'] is None for x in t for i in range(len(asked)))
        for sort, some in (('all', range(len(asked))), ('with a phrase', [i for i, r in enumerate(asked) if r.get('phrase')]), ('without', [i for i, r in enumerate(asked) if r.get('phrase') is False])):
            if sort != 'all' and not any('phrase' in r for r in asked) or not some: continue
            v = [m[i] for i in some]; print(f"  VERDICT {name}, {NAMES_[f]}, {'emptied' if cold else 'in memory'}, {sort} ({len(v)}): middle {at_(v, .5):.0f}, 95 of 100 {at_(v, .95):.0f}, 99 of 100 {at_(v, .99):.0f}, largest {max(v):.0f}, over 1 s {sum(x > 1000 for x in v)}, cut {cut_} | blocks, middle {at_([blocks[i] for i in some], .5):.0f}, 95 {at_([blocks[i] for i in some], .95):.0f}, from disk {at_([disk[i] for i in some], .5):.0f} and {at_([disk[i] for i in some], .95):.0f} | {'KEPT' if at_(v, .95) <= 1000 and at_(v, .99) <= 2500 else 'MISSED'}", flush=True)
def index_(name, on): psql(f"update pg_index set indisvalid = {'true' if on else 'false'} where indexrelid = '{name}'::regclass;")
if GROUPS_:
    asked = LIST_['no project']; threes = [dict(x, has_all=y['has_all'], has_match=y['has_match']) for x, y in zip(asked, S_) if x['words'] == 3]; near_ = lambda part: min(threes, key=lambda x: abs(x['has_match'] / every_ - part)); two__ = {'many': near_(.25), 'few': near_(.0005)}; psql("set maintenance_work_mem = '4GB'; set max_parallel_maintenance_workers = 8; " + ''.join(f"drop index if exists z_places.words_filled_g{g};" for g in GROUPS_)); SIZE_ = lambda n: int(psql(f"select pg_relation_size('{n}') / 8192").strip()); PLAIN_ = 'z_places.words_filled_word'
    for k, x in two__.items(): print(f"THREE WORDS, {k}: search {x['i']}, all three in {x['has_all'] / every_:.1%} of the documents, {x['has_match']} match ({x['has_match'] / every_:.2%})", flush=True)
    print(f"INDEX (word, no): {SIZE_(PLAIN_):,} pages", flush=True); few_ = {}; done_ = []
    def one__(f, x):
        cold, warm = [], []
        for _ in range(3): emptied(); cold.append(json.loads(psql(BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(x)[1]});\nrollback;\n"))[0])
        for _ in range(3): warm.append(json.loads(psql(BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(x)[1]});\nrollback;\n"))[0])
        t = lambda v: S.median(y['Execution Time'] + y['Planning Time'] for y in v); return dict(cold=t(cold), warm=t(warm), disk=cold[0]['Plan']['Shared Read Blocks'], blocks=warm[-1]['Plan']['Shared Hit Blocks'] + warm[-1]['Plan']['Shared Read Blocks'])
    def both_(f, g):
        for k, x in two__.items(): few_[k, f] = one__(f, x); v = few_[k, f]; w = few_[k, 'W']; out.write(json.dumps(dict(kind='three', which=k, form=f, group=g, **v)) + '\n'); print(f"THREE WORDS, {k}, {NAMES_[f]}, alone: emptied {v['cold']:.0f} ms, {v['disk']:,} blocks from disk | in memory {v['warm']:.0f} ms, {v['blocks']:,} blocks | over (word, no): emptied {v['cold'] / w['cold']:.2f}, in memory {v['warm'] / w['warm']:.2f}", flush=True)
        for _ in range(2): run_(f, asked, 'no project')
        run_(f, asked, 'no project', cold=False, counts=False); run_(f, asked, 'no project', cold=False)
    both_('W', None)
    for f, g in GROUP_.items():
        t_ = time.time(); psql(f"set maintenance_work_mem = '4GB'; set max_parallel_maintenance_workers = 8; create index words_filled_g{g} on z_places.words_filled ((no / {g}), word, no) include (places) with (fillfactor = 70); vacuum (analyze) z_places.words_filled;"); print(f"INDEX by groups of {g}: built in {time.time() - t_:.0f} s, {SIZE_(f'z_places.words_filled_g{g}'):,} pages", flush=True); index_(PLAIN_, False); [index_(f'z_places.words_filled_g{o}', False) for o in done_]
        try:
            both_(f, g)
            used = psql(f"select pg_stat_force_next_flush(); select coalesce(idx_scan, 0) from pg_stat_all_indexes where indexrelid = 'z_places.words_filled_g{g}'::regclass").split()[-1]; print(f"THE INDEX by groups of {g} was looked up {used} times", flush=True)
            if used == '0': stop('the function did not take the index by groups')
        finally: index_(PLAIN_, True); [index_(f'z_places.words_filled_g{o}', True) for o in done_]
        done_.append(g)
        for cold in (True, False):
            a, b = ([S.median(t[i]['ms'] for t in held_['no project', y, cold]) for i in range(len(asked))] for y in ('W', f)); r = [y / x for x, y in zip(a, b)]; print(f"GROUPS OF {g} OVER (word, no), {'emptied' if cold else 'in memory'}, 58 searches five at once: middle {at_(b, .5) / at_(a, .5):.2f}, 95 of 100 {at_(b, .95) / at_(a, .95):.2f}, 99 of 100 {at_(b, .99) / at_(a, .99):.2f}, all together {sum(b) / sum(a):.2f} | search by search: middle {at_(r, .5):.2f}, largest {max(r):.2f}, more than 1.3 times as slow {sum(x > 1.3 for x in r)} of {len(r)}", flush=True)
        worst = max(few_[k, f][w] / few_[k, 'W'][w] for k in two__ for w in ('cold', 'warm')); print(f"RULE, groups of {g}: at most 1.3 times as slow in each of the four: {'YES' if worst <= 1.3 else 'NO'} (largest {worst:.2f})", flush=True)
    if opt.get('drop', 'yes') == 'yes': psql(''.join(f'drop index z_places.words_filled_g{g};' for g in GROUPS_)); print('THE INDEXES BY GROUPS ARE GONE again', flush=True)
    sys.exit(0)
if opt.get('opens'):  # past times that open as many older versions as production's do
    NEWEST_ = when_(psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents_made").strip())
    def stood_(back): c_ = (NEWEST_ - datetime.timedelta(seconds=back)).strftime('%Y-%m-%dT%H:%M:%S.%fZ'); return c_, [int(v) for v in psql(f"select count(*), count(*) filter (where a.created_at <= '{c_}') from z_places.documents_made d join public.artifacts a on a.id = d.artifact_id where d.created_at > '{c_}'").split('\t')]
    import math
    KEEP_ = {name: [dict(x) for x in v if x['n'][1:] == '7'] for name, v in LIST_.items()}; CURVE_ = [tuple(float(v) for v in p_.split(':')) for p_ in opt['opens'].split(',')]
    def aim_(seconds):  # production's count at this age, between its measured ages by their logarithms
        m = min(max(seconds / 60, CURVE_[0][0]), CURVE_[-1][0]); k = max(i for i, (u, _) in enumerate(CURVE_) if u <= m); (u, v), (w, z) = CURVE_[k], CURVE_[min(k + 1, len(CURVE_) - 1)]
        return v if w == u else math.exp(math.log(v) + (math.log(m) - math.log(u)) / (math.log(w) - math.log(u)) * (math.log(z) - math.log(v)))
    AT_ = {}
    for t in sorted({x['as_of'] for v in LIST_.values() for x in v}, reverse=True):
        sec = (MOMENT - when_(t)).total_seconds(); aim = aim_(sec); lo, hi = -60.0, 86400.0; was = stood_((NEWEST_ - when_(t)).total_seconds())[1]
        for _ in range(24):
            mid = (lo + hi) / 2; lo, hi = (mid, hi) if stood_(mid)[1][1] < aim else (lo, mid)
        c_, n_ = stood_(hi); AT_[t] = c_; out.write(json.dumps(dict(kind='past time', was=t, now=c_, aim=aim, opened_was=was[1], opened=n_[1])) + '\n'); print(f"PAST TIME, {sec / 60:.0f} minutes old: production opens {aim:,.0f} | as it was the copy opens {was[1]:,} of {was[0]:,} changed | now {n_[1]:,} of {n_[0]:,}{'' if abs(n_[1] - aim) <= max(3, .1 * aim) else ' NOT NEAR ITS AIM'}", flush=True)
    for name in LIST_: LIST_[name] = [dict(x, as_of=AT_[x['as_of']]) for x in LIST_[name]]
    COMMON_ = [dict(x, as_of=AT_[x['as_of']]) for x in COMMON_]; out.flush(); print(f'THE PAST TIMES are written down ({len(AT_)} of them) before any question of this run is timed', flush=True)
if opt.get('what') == 'split':  # each question by itself, emptied before it: the documents' part and the older versions' part
    def under_(n):
        yield n
        for c in n.get('Plans', []): yield from under_(c)
    asked = LIST_['no project']; sums_ = {}
    for i, x in enumerate(asked):
        y = S_[i]; line = []
        for f in ('WB' if i % 2 else 'BW'):
            for cold in (True, False):
                if cold: emptied()
                text = 'set track_io_timing = on;\n' + BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, format json) execute z_d({args(x)[1]});\nrollback;\n"; g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
                if g.returncode: stop('the plan was refused: ' + g.stderr[-300:])
                top = json.JSONDecoder().raw_decode(g.stdout[g.stdout.index('['):])[0][0]; kids = next(n for n in under_(top['Plan']) if n['Node Type'] == 'Append')['Plans']; isold = lambda c: any(n['Node Type'] in ('Seq Scan', 'Bitmap Heap Scan', 'Index Scan') and n.get('Relation Name') == 'documents_made' and 'created_at >' in n.get('Filter', '') + n.get('Index Cond', '') + n.get('Recheck Cond', '') for n in under_(c)); old = [c for c in kids if isold(c)]; now = [c for c in kids if not isold(c)]
                if len(old) != 1 or len(now) != 1: stop(f'the two parts were not found: {len(now)} and {len(old)}')
                lim = [n for n in under_(old[0]) if n['Node Type'] == 'Limit']; row = dict(kind='split', form=f, cold=cold, n=x['n'], as_of=x['as_of'], words=y['words'], phrase=bool(y['phrase']), all=y['has_all'], match=y['has_match'], ms=top['Execution Time'] + top['Planning Time'], planning=top['Planning Time'], now=now[0]['Actual Total Time'] * now[0]['Actual Loops'], old=old[0]['Actual Total Time'] * old[0]['Actual Loops'], now_disk=now[0]['Shared Read Blocks'], old_disk=old[0]['Shared Read Blocks'], opened=max([n['Actual Loops'] for n in lim] or [0]), spill=top['Plan'].get('Temp Written Blocks', 0))
                out.write(json.dumps(row) + '\n'); sums_.setdefault((f, cold), []).append(row); line.append((f, cold, f"{NAMES_[f]}, {'emptied' if cold else 'in memory'} {row['ms']:.0f} (documents {row['now']:.0f}, older {row['old']:.0f})"))
        out.flush(); print(f"SPLIT {y['i']}: {y['words']} words{', a phrase' if y['phrase'] else ''}, {y['has_all']:,} with all, {y['has_match']:,} match, {row['opened']:,} older versions opened | " + ' | '.join(t for _, _, t in sorted(line, key=lambda v: (v[0] != 'W', not v[1]))), flush=True)
    for (f, cold), v in sorted(sums_.items(), key=lambda k: (k[0][0] != 'W', not k[0][1])):
        t = lambda k: f"{at_([r[k] for r in v], .5):.0f} / {at_([r[k] for r in v], .95):.0f} / {at_([r[k] for r in v], .99):.0f}, over 1 s {sum(r[k] > 1000 for r in v)}, over 2.5 s {sum(r[k] > 2500 for r in v)}"; print(f"ALL {len(v)}, {NAMES_[f]}, {'emptied before each question' if cold else 'in memory'}, middle / 95 / 99 ms: whole {t('ms')} | documents' part {t('now')} | older versions {t('old')} | opened, middle and largest {at_([r['opened'] for r in v], .5):,} and {max(r['opened'] for r in v):,} | with temporary files {sum(r['spill'] > 0 for r in v)}", flush=True)
    sys.exit(0)
if opt.get('what') == 'plan':
    asked = LIST_['no project']; run_('W', asked, 'no project'); first_ = held_['no project', 'W', True][0]; order_ = sorted(range(len(asked)), key=lambda i: first_[i]['ms']); picks_ = {'the slowest': order_[-1], 'at 95 of 100': order_[max(0, -(-len(order_) * 95 // 100) - 1)], 'at 75 of 100': order_[max(0, -(-len(order_) * 75 // 100) - 1)]}
    def own__(n): return n['Actual Total Time'] * n['Actual Loops'] - sum(c['Actual Total Time'] * c['Actual Loops'] for c in n.get('Plans', []) if c.get('Parent Relationship') != 'InitPlan' or True)
    def show_(n, d=0):
        print(f"    {'  ' * d}{n['Node Type']} {n.get('Relation Name') or n.get('CTE Name') or n.get('Function Name') or ''} {n.get('Index Name', '')}{' as ' + n['Subplan Name'] if 'Subplan Name' in n else ''} | planned {n['Plan Rows']:,} rows {n['Actual Rows'] * n['Actual Loops']:,.0f} in {n['Actual Loops']:,} | with what is under it {n['Actual Total Time'] * n['Actual Loops']:.0f} ms, its own {own__(n):.0f} | hit {n['Shared Hit Blocks']:,} read {n['Shared Read Blocks']:,}, waited {n.get('Shared I/O Read Time', 0):.0f} ms" + (f" | temporary blocks {n['Temp Written Blocks']:,}" if n.get('Temp Written Blocks') else ''), flush=True); [show_(c, d + 1) for c in n.get('Plans', [])]
    LOAD_ = "load 'auto_explain'; set auto_explain.log_min_duration = 0; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on; set auto_explain.log_timing = on; set auto_explain.log_nested_statements = on; set auto_explain.log_format = json; set client_min_messages = log; set track_io_timing = on;\n"
    for which, i in picks_.items():
        x, y = asked[i], S_[i]
        for f in 'WB':
            for cold in (True, False):
                if cold: emptied()
                text = (LOAD_ if f == 'W' else 'set track_io_timing = on;\n') + BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, format json) execute z_d({args(x)[1]});\nrollback;\n"; g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
                if g.returncode: stop('the plan was refused: ' + g.stderr[-300:])
                top = json.JSONDecoder().raw_decode(g.stdout[g.stdout.index('['):])[0][0]; out.write(json.dumps(dict(kind='plan', which=which, form=f, cold=cold, outer=top)) + '\n'); print(f"PLAN, {which}: search {y['i']}, {y['words']} words{', a phrase' if y['phrase'] else ''}, all words in {y['has_all']:,} documents, {y['has_match']:,} match | {NAMES_[f]}, {'emptied' if cold else 'in memory'}: {top['Execution Time']:.0f} ms, planning {top['Planning Time']:.0f}", flush=True); show_(top['Plan'])
                inner = []; at = 0
                while (k := g.stderr.find('plan:', at)) >= 0:
                    j = g.stderr.find('{', k); at = k + 5
                    if j < 0: break
                    try: v, end = json.JSONDecoder().raw_decode(g.stderr[j:].replace('\t', ' '))
                    except ValueError: continue
                    at = j + end
                    if 'hits' in v.get('Query Text', '') and 'explain' not in v.get('Query Text', '')[:60].lower() and 'Actual Total Time' in v['Plan'] and 'prepare z_d' not in v.get('Query Text', ''): inner.append(v)
                for v in inner: out.write(json.dumps(dict(kind='inner', which=which, form=f, cold=cold, inner=v)) + '\n'); print('   INSIDE THE FUNCTION:', flush=True); show_(v['Plan'])
                if f == 'W' and not inner: stop('the plan inside the function was not caught')
    sys.exit(0)
for name, asked in LIST_.items():
    turn = ('WVHPB', 'BPHVW', 'HWBPV')
    for k in range(PER if name == 'no project' else min(PER, 2)): [run_(f, asked, name) for f in turn[k % 3]]
    verdict_(name, asked, True)
    for f in 'WVHPB':
        run_(f, asked, name, cold=False, counts=False)
        for _ in range(PER if name == 'no project' else 1): run_(f, asked, name, cold=False)
    verdict_(name, asked, False)
    for cold in (True, False):
        B_ = [S.median(t[i]['ms'] for t in held_[name, 'B', cold]) for i in range(len(asked))]
        for f in 'VH': v = [S.median(t[i]['ms'] for t in held_[name, f, cold]) for i in range(len(asked))]; r = [at_(v, p) / at_(B_, p) for p in (.5, .95, .99)]; print(f"WHILE IT FILLS, {name}, {NAMES_[f]} over today's form, {'emptied' if cold else 'in memory'}: middle {r[0]:.2f}, 95 of 100 {r[1]:.2f}, 99 of 100 {r[2]:.2f}, all together {sum(v) / sum(B_):.2f} | more than 1.15 and 20 ms slower: {sum(x > 1.15 * y and x > y + 20 for x, y in zip(v, B_))} of {len(v)} | AT MOST 1.15: {'YES' if max(r) <= 1.15 else 'NO'}", flush=True)
for cold in (True, False):
    for f in 'WVHPB':
        if not cold: run_(f, COMMON_, 'common words', cold=False, counts=False)
        for _ in range(2): run_(f, COMMON_, 'common words', cold=cold)
        for sort in dict.fromkeys(x['sort'] for x in C_): print(f"  COMMON, {NAMES_[f]}, {'emptied' if cold else 'in memory'}, {sort}: " + ' '.join(f"{S.median(x[i]['ms'] for x in held_['common words', f, cold]):.0f}" for i, r in enumerate(COMMON_) if r['sort'] == sort) + ' ms', flush=True)
known_ = [r for r in listed_ if not r['T']]; fresh_ = [r for r in known_ if age_(r) < 86400]
for f in 'WVHPB' + 'BPHVW': run_(f, fresh_, 'recorded searches, less than a day')
verdict_('recorded searches, less than a day', fresh_, True)
# THE ANSWERS, all forms beside today's, and a control that leaves the phrase untested
FORM['G'] = FORM['W'].replace('v.search @@ q.tsq', 'v.search @@ q.tsq is not null'); tell_ = collections.Counter()
if FORM['G'] == FORM['W']: stop('the control was not made')
for name, asked in (('made', LIST_['no project']), ('made, with projects', LIST_['the projects of the list']), ('common', COMMON_), ('recorded', known_)):
    for r in asked:
        whole = trimmed({f: wholelist(f, r) for f in 'BWVHP'}); tell_[name, 'asked'] += 1; tell_[name, 'with a row'] += bool((whole['B'] or '').strip()); tell_[name, 'cut'] += any(v is None for v in whole.values())
        for f in 'WVHP': tell_[name, f] += whole[f] is not None and whole[f] == whole['B']
        if name == 'made' and r['phrase']: tell_['control', 'asked'] += 1; tell_['control', 'seen'] += wholelist('G', r) != whole['B']
    print(f"THE SAME ANSWERS as today's form, {name}: asked {tell_[name, 'asked']}, with a row {tell_[name, 'with a row']}, cut {tell_[name, 'cut']} | " + ', '.join(f"{NAMES_[f]} {tell_[name, f]}" for f in 'WVHP'), flush=True); bad += any(tell_[name, f] != tell_[name, 'asked'] for f in 'WVHP')
print(f"CONTROL, the phrase left untested: another answer in {tell_['control', 'seen']} of {tell_['control', 'asked']}", flush=True)
if not tell_['control', 'seen']: stop('the control was not seen')
sys.exit(1 if bad else 0)
