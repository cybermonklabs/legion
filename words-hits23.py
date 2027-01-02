"""words-hits5.py: run by words2.py (early=words-hits5.py; this script ends the run), on the tables that words-hits3.py filled and gave made words. It times the statement of the second pull request, which reads document_words without a function, beside the statement of the main it starts from. Both are printed from the program's source (new-*.sql, base-*.sql) and sent whole, as the program sends them for the documents' words of a search at a past time: as the tables' owner, 64 MB, custom plans.
S: the table of words is full. V: it is empty, no document has its rows yet. H: half of the documents have their rows. B: the main that the change starts from.
58 made searches without a project and the same 58 with the projects of recorded searches, each at a past time that opens as many older versions as production does at that age (opens=). Five at once, passes= from emptied memory and as many from memory.
RULE, fixed by the architect before the numbers: with and without a project, with the table empty, half filled and full, emptied and from memory: the same answers as the base, and at the middle and at 95 of 100 at most 1.15 of it. Single searches more than 15 % and 50 ms slower are listed. 1 s at 95 and 2.5 s at 99 of 100 are told and decide nothing here.
Then: searches with an author or a status (the documents' part of the one statement they take), very common words, plans of questions 7, 48 and 57, and the answers of all forms with two controls: the phrase left untested, and the project left untested."""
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
HEAD_ = opt.get('head', ''); print('THE STATEMENTS come from', HEAD_ + 'new-*.sql and', HEAD_ + 'base-*.sql', flush=True); print('PAGES, the row store of the words:', psql("select relpages || ' pages, ' || relallvisible || ' of them all visible, ' || reltuples::bigint || ' rows' from pg_class where oid = 'z_places.words_filled'::regclass").strip(), flush=True)
READY_ = 'v.words_version = v.number'; HALF_ = int(psql('select percentile_disc(0.5) within group (order by words_no) from z_places.documents_made').strip()); GROUPS_ = []; SEEN_AT = "'2026-11-15T07:01:28.123456Z'"; TEXT_ = {}
psql('drop table if exists z_places.words_empty; create table z_places.words_empty (like z_places.words_filled including defaults); create index on z_places.words_empty (word, no) include (places); vacuum (analyze) z_places.words_empty;')
OUTER_ = "   where v.search @@ q.tsq\n  union all"; LOOSER_ = "(case when querytree(q.tsq) = 'T' then q.tsq else regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery end)"
def put_(t, a, b, n=1, what=''):
    if t.count(a) != n: stop(f'the statement is another: {what or a[:80]} stands {t.count(a)} times')
    return t.replace(a, b)
AGAINST_ = opt.get('against', '')  # against=c113-: the base is an earlier commit's new statement, which reads the rows of words as well, and both run with the table full
VERSION_ = opt.get('versionindex') == 'yes'  # the same statement, but each version is looked up by its number and time in an index of its own, which is built here and dropped at the end
for what in ('words-documents', 'documents-list', 'documents-filtered'):
    for side in ('new', 'base'):
        t = open(os.path.join(HERE, f'{AGAINST_}new-{what}.sql' if AGAINST_ and side == 'base' else f'{HEAD_}{side}-{what}.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t, words_ = re.subn(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
        if (words_ > 0) != (side == 'new' or bool(AGAINST_)) or t.count('z_places.documents_made') < 2 or SEEN_AT not in t: stop(f'{side}-{what}.sql is another: {words_} readings of the words, {t.count("z_places.documents_made")} of the documents')
        if VERSION_ and side == 'new':
            for a_ in ('n.artifact_id = changed.id and ', 'l.artifact_id = n.artifact_id and '):
                if t.count(a_) != 1: stop(f'the look-up of a version is another: {t.count(a_)} times {a_}')
                t = t.replace(a_, a_ + f"({a_[0]}.number, {a_[0]}.created_at) <= (2147483647, 'infinity') and ")
        if side == 'base': TEXT_['B', what] = t; continue
        TEXT_['S', what] = t; TEXT_['V', what] = put_(t, READY_, 'v.number < 0').replace('z_places.words_filled', 'z_places.words_empty'); TEXT_['H', what] = put_(t, READY_, f'{READY_} and v.words_no <= {HALF_}')
        if what == 'documents-list':
            i, j = t.index('        having '), t.index('::tsquery\n      )\n      select hits.artifact_id'); TEXT_['K', what] = put_(t[:i] + '        having true' + t[j + len('::tsquery'):], OUTER_, OUTER_.replace('@@ q.tsq', '@@ ' + LOOSER_))
            k = t.index('with hits as materialized'); m = re.search(r"\(\$2 = '' or (?:p\.key|a\.project_key) = \$2\)", t[k:]); TEXT_['L', what] = t[:k + m.start()] + 'true' + t[k + m.end():]
NAMES_ = {'S': 'the new statement, table full', 'V': 'the new statement, table empty', 'H': 'the new statement, table half filled', 'B': 'the base', 'K': 'CONTROL the phrase untested', 'L': 'CONTROL the project untested'}
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local statement_timeout = '{LIMIT}s';\n"
print('THE ROLE:', psql(BEGIN + "select current_user = (select tableowner from pg_tables where schemaname = 'public' and tablename = 'artifacts');\nrollback;").strip(), '(t: the owner of the tables)', flush=True)
args0_ = args
def args(r):
    if not r.get('status') and not r.get('author'): return args0_(r)
    ask = dict(U.parse_qsl(U.urlsplit(r['target']).query)); return ask.get('project', ''), ', '.join(q(v) for v in (r['query'], ask.get('project', ''), 100, r['query'], '{}', r.get('status', ''), r.get('author', ''), None, who, r.get('viewer', viewer)))
def prepared(f, r, what):
    what = {COUNTED: 'words-documents'}.get(what, what); t = TEXT_[f, 'documents-filtered' if what == 'words-documents' and (r.get('status') or r.get('author')) else what].replace(SEEN_AT, "'" + r['as_of'] + "'")
    return f"prepare z_d{TYPES} as {t};\n"
def wholelist(f, r):  # how many rows and one sum over the ordered list
    what = 'documents-filtered' if r.get('status') or r.get('author') else 'documents-list'; order = 'x.r desc, x.updated_at desc, x.id' if what == 'documents-filtered' else 'x.r desc, x.created_at desc, x.id'
    t = TEXT_[f, what].replace(SEEN_AT, "'" + r['as_of'] + "'"); got = psql(BEGIN + f"prepare z_d{TYPES} as select count(*), coalesce(md5(string_agg(x::text, ' ' order by {order})), '') from ({t}\n) x;\nexecute z_d({args(r)[1]});\nrollback;\n", may=True); return None if got is None else tuple(got.split())
def whole_(f, r):  # the whole statement's four parts, each as a set
    got = psql(BEGIN + prepared(f, r, 'words-documents') + f'execute z_d({args(r)[1]});\nrollback;\n', may=True); return None if got is None else [sorted(json.dumps({**y, 'ids': sorted(y['ids'].split(' '))} if isinstance(y, dict) and isinstance(y.get('ids'), str) else y, sort_keys=True) for y in json.loads(v)) for v in got.strip('\n').split('\t')]  # the ids that are only counted stand in one string in no order of their own
# THE SEARCHES
import urllib.parse as U_
def made_search(x, n, like, project): t = dict(q=x['query']); t.update(dict(project=args(like)[0]) if project and args(like)[0] else {}); return dict(x, target='/x?' + U_.urlencode(t), as_of=like['as_of'], n=n, kinds='all', T=False)
LIST_ = {'no project': [made_search(x, f"m{x['i']}", young_[k % len(young_)], False) for k, x in enumerate(S_)], 'the projects of the list': [made_search(x, f"p{x['i']}", young_[k % len(young_)], True) for k, x in enumerate(S_)]}; COMMON_ = [made_search(x, f'c{k}', young_[0], False) for k, x in enumerate(C_)]
if 'fifty' in opt.get('sets', ''):  # fifty=<numbers>: the recorded phrase searches that the index of pairs could serve, asked at their own past times
    by_n_ = {str(r['n']): r for r in rows}; LIST_['the phrases'] = [dict(by_n_[n], n='r' + n, T=False) for n in opt['fifty'].split(',')]; print('THE PHRASES:', len(LIST_['the phrases']), flush=True)
if 'plain' in opt.get('sets', ''):  # any=<comments>,...: common words joined by OR until about so many comments hold one of them, a week before the newest text, chosen as form-zero-held7.py chooses them. No word is printed
    newest_ = psql("select to_char((select max(started_at) from public.search_text_versions) at time zone 'UTC' - interval '7 days', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')").strip(); STANDS_ = lambda t: f"v.started_at <= '{t}'::timestamptz and v.ended_at > '{t}'::timestamptz"; few_2 = min(100.0, 100 * 12000 / float(psql("select greatest(1, reltuples) from pg_class where oid = 'public.search_text_versions'::regclass").strip()))
    held_by_ = [l.split(' ') for l in psql(f"set work_mem = '512MB'; select array_to_string(tsvector_to_array(v.search), ' ') from public.search_text_versions v tablesample system ({few_2}) repeatable (7377) where v.kind = 'comment' and {STANDS_(newest_)};").splitlines()]
    held_by_ = [frozenset(w for w in v if re.fullmatch('[a-z]{4,14}', w)) for v in held_by_]; comments_ = float(psql(f"set max_parallel_workers_per_gather = 8; select count(*) from public.search_text_versions v where v.kind = 'comment' and {STANDS_(newest_)};").strip()); common_ = [w for w, _ in collections.Counter(w for v in held_by_ for w in v).most_common(300)]; stays_ = set(psql('select w from unnest(array[' + ', '.join(q(w) for w in common_) + "]) w where to_tsquery('english', w)::text = quote_literal(w);").split('\n')); common_ = [w for w in common_ if w in stays_][:80]; LIST_['plain words'] = []
    for at_2, size_2 in enumerate(map(int, opt['any'].split(','))):
        best_ = []
        for a_ in range(0, 40):
            all_2 = set()
            for b_ in range(a_, min(a_ + 30, len(common_))): all_2 |= {i for i, v in enumerate(held_by_) if common_[b_] in v}; best_.append((abs(len(all_2) / max(1, len(held_by_)) * comments_ - size_2), a_, b_ + 1))
        exact_2 = []
        for _, a_, b_ in sorted(best_)[:4]: t_2 = ' OR '.join(common_[a_:b_]); exact_2.append((int(psql(f"select count(*) from public.search_text_versions v where v.kind = 'comment' and {STANDS_(newest_)} and v.search @@ websearch_to_tsquery('english', {q(t_2)});").strip()), b_ - a_, t_2))
        n_2, many_2, t_2 = min(exact_2, key=lambda t: abs(t[0] - size_2)); LIST_['plain words'].append(dict(made_search(dict(query=t_2, sort='plain'), 'ABCDEFGHIJ'[at_2], dict(as_of=newest_, target='/x?q=x'), False))); print(f"PLAIN {'ABCDEFGHIJ'[at_2]}: {many_2} words joined by OR, {n_2:,} comments hold one of them, wanted {size_2:,}", flush=True)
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
def seen_(f):  # the base must run without the index: for its turn the planner does not see it
    if VERSION_: psql(f"update pg_catalog.pg_index set indisvalid = {'true' if f == 'S' else 'false'} where indexrelid = 'public.artifact_versions_number_time'::regclass;")
def run_(f, asked, name, cold=True, counts=True):
    seen_(f); left = emptied() if cold else None; todo = list(enumerate(asked)); got = {}; lock = threading.Lock()
    def one_():
        while True:
            with lock:
                if not todo: return
                i, r = todo.pop(0)
            x = psql(BEGIN + prepared(f, r, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
            if x is None: got[i] = dict(ms=float(LIMIT) * 1000, disk=None, blocks=None); continue
            x = json.loads(x)[0]; top = x['Plan']; got[i] = dict(ms=x['Planning Time'] + x['Execution Time'], planning=x['Planning Time'], planning_disk=x.get('Planning', {}).get('Shared Read Blocks', 0), disk=top['Shared Read Blocks'], blocks=top['Shared Hit Blocks'] + top['Shared Read Blocks'])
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
def planned_(name, cold):
    for f in dict.fromkeys(k[1] for k in held_ if k[0] == name and k[2] == cold):
        v = [x.get('planning', 0) for t in held_[name, f, cold] for x in t.values()]; d = [x.get('planning_disk', 0) for t in held_[name, f, cold] for x in t.values()]; print(f"  PLANNING, {name}, {NAMES_[f]}, {'emptied' if cold else 'in memory'}: middle {at_(v, .5):.0f} ms, 95 of 100 {at_(v, .95):.0f}, largest {max(v):.0f}, blocks from disk for it, largest {max(d):,}", flush=True)
def index_(name, on): psql(f"update pg_index set indisvalid = {'true' if on else 'false'} where indexrelid = '{name}'::regclass;")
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
# THE TIMES
list_ = lambda f, name, cold, n: [S.median(t[i]['ms'] for t in held_[name, f, cold]) for i in range(n)]
def rule_(name, asked, cold, forms='SHV'):
    global bad
    forms = ''.join(f for f in forms if f in SIDES_)
    b = list_('B', name, cold, len(asked))
    for f in forms:
        v = list_(f, name, cold, len(asked)); r = [at_(v, p) / at_(b, p) for p in (.5, .95, .99)]; slow = sorted(((y / x, asked[i]['n'], x, y) for i, (x, y) in enumerate(zip(b, v)) if y > 1.15 * x and y > x + 50), reverse=True); ok = max(r[:2]) <= 1.15; bad += not ok
        print(f"THE RULE, {name}, {NAMES_[f]}, {'emptied' if cold else 'in memory'}: {'HOLDS' if ok else 'BROKEN'}, over the base at the middle {r[0]:.2f}, at 95 of 100 {r[1]:.2f} (at 99 {r[2]:.2f}), all together {sum(v) / sum(b):.2f} | faster by 15 % {sum(y < x / 1.15 for x, y in zip(b, v))}, slower by 15 % and 50 ms {len(slow)} of {len(v)}", flush=True)
        if AGAINST_: o_ = [(sum(x > l for x in b), sum(x > l for x in v)) for l in (1000, 2500)]; more_ = any(y > x for x, y in o_); bad += more_; print(f"THE RULE, {name}, {'emptied' if cold else 'in memory'}, not more of them over a limit: {'BROKEN' if more_ else 'HOLDS'} | over 1 s {o_[0][0]} before, {o_[0][1]} now; over 2.5 s {o_[1][0]} and {o_[1][1]} of {len(v)}", flush=True)
        for g in range(0, len(slow), 12): print('   SLOWER, base and new in ms: ' + ', '.join(f'{n} {x:.0f} {y:.0f}' for _, n, x, y in slow[g:g + 12]), flush=True)
def over_(name, asked, cold):
    for f in [f for f in 'SHVB' if f in SIDES_]: v = list_(f, name, cold, len(asked)); print(f"  OVER THE LIMITS, {name}, {NAMES_[f]}, {'emptied' if cold else 'in memory'}: over 1 s {sum(x > 1000 for x in v)}, over 2.5 s {sum(x > 2500 for x in v)} of {len(v)} | the slowest: " + ', '.join(f"{asked[i]['n']} {v[i]:.0f}" for i in sorted(range(len(v)), key=lambda i: -v[i])[:6]), flush=True)
def sameparts_():  # the whole statement's four parts, the newer statement beside the one before it, for two readers
    global bad; less_reader_ = json.loads(viewer) if isinstance(viewer, str) else dict(viewer); less_reader_['sees'] = less_reader_['sees'][::2]
    for name, asked in LIST_.items():
        if {'no project': 'none', 'the phrases': 'fifty', 'plain words': 'plain'}.get(name, 'projects') not in opt.get('sets', 'none').split(','): continue
        for who_, v_ in (('a reader who sees every project', None), ('a reader who sees half of them', less_reader_)):
            same_ = some_ = other_ = 0
            for x in asked:
                x = dict(x, viewer=v_) if v_ else x; b, s_ = whole_('B', x), whole_('S', x); same_ += b is not None and b == s_; some_ += bool(b and any(b))
                if v_: other_ += whole_('S', {k: y for k, y in x.items() if k != 'viewer'}) != s_
            bad += same_ != len(asked); print(f'THE WHOLE STATEMENT, {name}, {who_}: the same four parts in {same_} of {len(asked)}, with a row {some_}' + (f' | CONTROL, the other reader: another answer in {other_}' if v_ else ''), flush=True)
PART_ = opt.get('part', 'all'); TURNS_ = ('SB', 'BS', 'SB', 'BS') if AGAINST_ else ('SVHB', 'BHVS', 'HBSV', 'VSBH'); SIDES_ = opt.get('sides', 'SB' if AGAINST_ else 'SVHB'); SETS_ = opt.get('sets', 'none,projects,filters').split(','); COLD_ = opt.get('cold', 'yes') != 'no'; TURNS_ = tuple(''.join(f for f in t if f in SIDES_) for t in TURNS_); EACH_ = ''.join(f for f in 'SVHB' if f in SIDES_)
if 'B' not in SIDES_ or len(SIDES_) < 2 or set(SIDES_) - set('SVHB') or set(SETS_) - {'none', 'projects', 'filters', 'fifty', 'plain'}: stop('sides= or sets= names something that is not there')
print(f'SETS {SETS_}, TABLE STATES {SIDES_} (S full, V empty, H half, B the base)', flush=True)
if AGAINST_: NAMES_['S'], NAMES_['B'] = f'the newer statement ({HEAD_[:-1]})', f'the one before it ({AGAINST_[:-1]})'; print('AGAINST: both statements read the rows of words, table full:', NAMES_['B'], 'is the base', flush=True)
if VERSION_:
    NAMES_['S'] = 'with the version index'; t_ = time.time(); psql("set maintenance_work_mem = '2GB'; create index if not exists artifact_versions_number_time on public.artifact_versions (artifact_id, number, created_at); vacuum (analyze) public.artifact_versions;"); print(f"THE VERSION INDEX is built in {time.time() - t_:.0f} s: {psql('select pg_size_pretty(pg_relation_size(' + chr(39) + 'public.artifact_versions_number_time' + chr(39) + '))').strip()}", flush=True)
    for name, asked in LIST_.items():
        if {'no project': 'none', 'the phrases': 'fifty', 'plain words': 'plain'}.get(name, 'projects') not in SETS_: continue
        took_ = {}
        for f in 'SB': seen_(f); took_[f] = sum('artifact_versions_number_time' in psql(BEGIN + prepared(f, x, COUNTED) + f"explain (format json) execute z_d({args(x)[1]});\nrollback;\n") for x in asked)
        print(f"THE VERSION INDEX IS TAKEN, {name}: in {took_['S']} of {len(asked)} plans with it, in {took_['B']} of the base", flush=True)
        if not took_['S'] and not SMALL: stop('the planner never takes the index')
        if took_['B']: stop('the base takes the index too')
if PART_ in ('speed', 'sameparts') and opt.get('parts') == 'yes': sameparts_()
if PART_ in ('all', 'times', 'speed'):
    for name, asked in LIST_.items():
        if {'no project': 'none', 'the phrases': 'fifty', 'plain words': 'plain'}.get(name, 'projects') not in SETS_: continue
        if COLD_:
            for k in range(PER): [run_(f, asked, name) for f in TURNS_[k % 4]]
            verdict_(name, asked, True); over_(name, asked, True); rule_(name, asked, True); planned_(name, True)
        for f in EACH_: run_(f, asked, name, cold=False, counts=False)
        for k in range(PER):
            for f in TURNS_[k % 4]: run_(f, asked, name, cold=False, counts=False); run_(f, asked, name, cold=False)
        verdict_(name, asked, False); over_(name, asked, False); rule_(name, asked, False); planned_(name, False)
def under_(n):
    yield n
    for c in n.get('Plans', []): yield from under_(c)
def plans_(xs):
    for x in xs:
        if True:
            for f in 'SB':
                for cold in (True, False):
                    if cold: emptied()
                    g = psql('set track_io_timing = on;\n' + BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, format json) execute z_d({args(x)[1]});\nrollback;\n", may=True)
                    if g is None: print(f"PLAN, question {x['n']}, {NAMES_[f]}, {'emptied' if cold else 'in memory'}: not within {LIMIT} s", flush=True); continue
                    top = json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]; out.write(json.dumps(dict(kind='plan', n=x['n'], form=f, cold=cold, outer=top)) + '\n'); by = collections.defaultdict(lambda: [0, 0, 0.0, 0.0]); nodes_ = []
                    for n in under_(top['Plan']):
                        own = lambda k: max(0, n.get(k, 0) - sum(c.get(k, 0) for c in n.get('Plans', []))); ms = max(0, n['Actual Total Time'] * n['Actual Loops'] - sum(c['Actual Total Time'] * c['Actual Loops'] for c in n.get('Plans', []))); what = (n.get('Index Name') if n['Node Type'] == 'Bitmap Index Scan' else n.get('Relation Name')) if 'Scan' in n['Node Type'] and (n.get('Relation Name') or n['Node Type'] == 'Bitmap Index Scan') else None
                        if what: what += ' by ' + n['Index Name'] if n['Node Type'] in ('Index Scan', 'Index Only Scan') else ''; y = by[what]; y[0] += own('Shared Read Blocks'); y[1] += own('Shared Hit Blocks'); y[2] += max(0, n.get('Shared I/O Read Time', 0) - sum(c.get('Shared I/O Read Time', 0) for c in n.get('Plans', []))); y[3] += ms
                        nodes_.append((ms, n))
                    hits = next((n for n in under_(top['Plan']) if n.get('Subplan Name') == 'CTE hits'), None); lists = [n for n in under_(top['Plan']) if n.get('Relation Name') == 'words_filled']
                    print(f"PLAN, question {x['n']}, {NAMES_[f]}, {'emptied' if cold else 'in memory'}: {top['Execution Time']:.0f} ms, planning {top['Planning Time']:.0f} | blocks from disk {top['Plan']['Shared Read Blocks']:,}, waited {top['Plan'].get('Shared I/O Read Time', 0):.0f} ms, hit {top['Plan']['Shared Hit Blocks']:,} | documents with all words {hits['Actual Rows'] * hits['Actual Loops'] if hits else -1:,.0f}, rows of words read {sum(n['Actual Rows'] * n['Actual Loops'] for n in lists):,.0f}", flush=True)
                    for what, y in sorted(by.items(), key=lambda v: -v[1][0] - v[1][1] / 1e6)[:7]: print(f"   BLOCKS of {what}: from disk {y[0]:,}, waited {y[2]:.0f} ms, hit {y[1]:,}, its own time {y[3]:.0f} ms", flush=True)
                    for ms, n in sorted([v for v in nodes_ if v[1]['Node Type'] not in ('CTE Scan', 'Result', 'Aggregate')], key=lambda v: -v[0])[:6]: print(f"   STEP {n['Node Type']} {n.get('Relation Name') or n.get('CTE Name') or ''} {n.get('Index Name', '')}{' of ' + n['Subplan Name'] if 'Subplan Name' in n else ''}: its own {ms:.0f} ms | rows {n['Actual Rows'] * n['Actual Loops']:,.0f} in {n['Actual Loops']:,}, planned {n['Plan Rows']:,}" + (f" | temporary blocks {n['Temp Written Blocks']:,}" if n.get('Temp Written Blocks') else ''), flush=True)
                    out.flush()
asked_plans_ = []
for name, letter in (('no project', 'm'), ('the projects of the list', 'p')):
    for x in LIST_[name]:
        if x['n'][1:] not in opt.get('plans', '7,48,57').split(',') or letter == 'p' and x['n'][1:] != opt.get('plans', '7,48,57').split(',')[0]: continue
        asked_plans_.append(x)
if PART_ in ('all', 'plans'): plans_(asked_plans_)
AUTHORS_ = [l.split('\t') for l in psql("select a.created_by->>'id', count(*) from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id where a.created_by->>'id' <> '' group by 1 order by 2 desc, 1").splitlines()]; STATES_ = [l.split('\t') for l in psql("select i.status, count(*) from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id join public.issues i on i.key = a.issue_key group by 1 order by 2 desc, 1").splitlines()]
if len(AUTHORS_) < 2 or len(STATES_) < 2: stop('there are not two authors and two states')
few_ = min(AUTHORS_, key=lambda v: abs(int(v[1]) - 50)); rare_ = min(STATES_, key=lambda v: abs(int(v[1]) - 500)); WITH_ = {'an author of many': dict(author=AUTHORS_[0][0]), 'an author of few': dict(author=few_[0]), 'a status of many': dict(status=STATES_[0][0]), 'a status of few': dict(status=rare_[0])}
print(f"AUTHORS: {len(AUTHORS_)}, the one of many wrote {AUTHORS_[0][1]} documents, the one of few {few_[1]} | STATES: {len(STATES_)}, {STATES_[0][1]} documents and {rare_[1]}", flush=True)
ten_ = LIST_['no project'][::6]; FILTERED_ = [dict(x, n=f"{x['n']}-{k}", sort=w, **v) for k, (w, v) in enumerate(WITH_.items()) for x in ten_]
if PART_ == 'explainof':
    for x in [x for x in COMMON_ if x['n'] in ('c5', 'c0', 'c8')]:
        for f in 'SB':
            g = psql(BEGIN + prepared(f, x, COUNTED) + f"explain (costs on) execute z_d({args(x)[1]});\nrollback;\n"); print(f"EXPLAIN, question {x['n']}, {x['sort']}, {NAMES_[f]}:", flush=True)
            for l in g.strip('\n').split('\n'): print('   E ' + l[:330], flush=True)
if PART_ == 'explaindiff':  # head=: the commit that was timed. head2=: the newer one. Where no plan differs the times stand; the questions whose plan differs are timed again
    def load2_(head):
        global TEXT_; old = TEXT_; TEXT_ = {}
        for what in ('words-documents', 'documents-list', 'documents-filtered'):
            for side in ('new', 'base'):
                t = open(os.path.join(HERE, f'{head}{side}-{what}.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t = re.sub(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
                if side == 'base': TEXT_['B', what] = t; continue
                n_ = t.count(READY_); n_ or stop('the newer statement tests the rows in another way'); TEXT_['S', what] = t; TEXT_['V', what] = t.replace(READY_, 'v.number < 0').replace('z_places.words_filled', 'z_places.words_empty'); TEXT_['H', what] = t.replace(READY_, f'{READY_} and v.words_no <= {HALF_}')
        new, TEXT_ = TEXT_, old; return new
    TWO_ = {'timed': TEXT_, 'newer': {**TEXT_, **load2_(opt['head2'])}}; differ_ = collections.defaultdict(list); price_ = lambda n: n.get('Function Name') == 'generate_series' or (n['Node Type'] == 'Aggregate' and len(n.get('Plans', [])) == 1 and price_(n['Plans'][0])); shape_ = lambda n: (n['Node Type'], n.get('Join Type'), n.get('Relation Name'), n.get('Index Name'), re.sub('[0-9]+', '', n.get('Subplan Name', '')), n.get('Parent Relationship'), 'Filter' in n, 'Index Cond' in n, tuple(shape_(c) for c in n.get('Plans', []) if not price_(c)))
    def asks_(which, f, x):
        global TEXT_; TEXT_ = TWO_[which]; t = prepared(f, x, COUNTED) + f"explain (format json) execute z_d({args(x)[1]});\n"; TEXT_ = TWO_['timed']; return t
    for name, asked in (('no project', LIST_['no project']), ('the projects of the list', LIST_['the projects of the list']), ('an author or a status', FILTERED_), ('very common words', COMMON_), ('recorded', listed_)):
        for f in 'SVHB':
            for x in asked:
                a, b = (shape_(json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]['Plan']) for g in (psql(BEGIN + asks_(w, f, x) + 'rollback;\n') for w in ('timed', 'newer')))
                if a != b: differ_[name, f].append(x)
            v = differ_[name, f]; print(f"PLANS, {name}, {NAMES_[f]}: another plan in {len(v)} of {len(asked)}" + (': ' + ' '.join(x.get('n', '?') if x.get('n', '').startswith(('m', 'p', 'c')) else '-' for x in v[:70]) if v and name != 'recorded' else ''), flush=True)
    for (name, f), v in differ_.items():
        if not v or f == 'B' or name == 'very common words': continue
        for cold in (True, False):
            took2_ = {}
            for w, g_ in (('today', 'B'), ('timed', f), ('newer', f)):
                TEXT_ = TWO_['newer' if w == 'newer' else 'timed']
                if not cold: run_(g_, v, 'differ', cold=False, counts=False)
                run_(g_, v, 'differ ' + name + w, cold=cold); took2_[w] = [held_['differ ' + name + w, g_, cold][-1][i]['ms'] for i in range(len(v))]
            TEXT_ = TWO_['timed']; b_, o_, n2_ = took2_['today'], took2_['timed'], took2_['newer']; print(f"TIMED AGAIN, {name}, {NAMES_[f]}, {len(v)} questions, {'emptied' if cold else 'in memory'}, middle / 95 of 100 / largest: today {at_(b_, .5):.0f} / {at_(b_, .95):.0f} / {max(b_):.0f}, the timed one {at_(o_, .5):.0f} / {at_(o_, .95):.0f} / {max(o_):.0f}, the newer {at_(n2_, .5):.0f} / {at_(n2_, .95):.0f} / {max(n2_):.0f} | newer to today {at_(n2_, .5) / at_(b_, .5):.2f} and {max(n2_) / max(b_):.2f}", flush=True)
if PART_ == 'plansame':  # head=: the form that was timed, head2=: the newer one. Plans alone, nothing runs: the part for versions without words must go by its index, and every other step must be the same. Control: the timed form with that part written so that no index fits
    def texts_(head):
        got = {}
        for what in ('words-documents', 'documents-list', 'documents-filtered'):
            for side in ('new', 'base'):
                t = open(os.path.join(HERE, f'{head}{side}-{what}.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t = re.sub(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
                if side == 'base': got['B', what] = t; continue
                if t.count(READY_) != 1: stop('the newer statement tests the rows in another way')
                got['S', what] = t; got['V', what] = t.replace(READY_, 'v.number < 0').replace('z_places.words_filled', 'z_places.words_empty'); got['H', what] = t.replace(READY_, f'{READY_} and v.words_no <= {HALF_}')
        return got
    PARTS_ = 'x.search is null and x.mime is null'; OLD_, NEW_ = texts_(HEAD_), texts_(opt['head2']); FORMS_ = 'SVH' + ('' if all(OLD_['B', w] == NEW_['B', w] for w in ('words-documents', 'documents-list', 'documents-filtered')) else 'B'); print(f"THE STATEMENTS: today's form is {'the same in both' if len(FORMS_) == 3 else 'another too'}; the new form differs in " + ', '.join(w for w in ('words-documents', 'documents-list', 'documents-filtered') if OLD_['S', w] != NEW_['S', w]), flush=True)
    import difflib
    for w in ('words-documents', 'documents-list', 'documents-filtered'):
        for l in difflib.unified_diff(OLD_['S', w].splitlines(), NEW_['S', w].splitlines(), lineterm='', n=0):
            if not l.startswith(('---', '+++', '@@')): print(f'   TEXT {w}: {l[:300]}', flush=True)
    if any(v.count(PARTS_) != 1 for v in OLD_.values()): stop('the part for versions without words stands elsewhere')
    CONTROL_ = {k: v.replace(PARTS_, '(x.search is null) is true and (x.mime is null) is true') for k, v in OLD_.items()}
    def below_(n):
        yield n
        for c in n.get('Plans', []): yield from below_(c)
    ispart_ = lambda n: n.get('Relation Name') == 'artifact_versions' and any(c.get('Index Name') == 'artifact_versions_without_words' for c in ([n] + [d for c in n.get('Plans', []) for d in below_(c)]))
    holds_ = lambda n: any(ispart_(c) for c in below_(n)); arm_ = lambda top: [c for n in below_(top) if n['Node Type'] in ('Append', 'Merge Append') for c in n.get('Plans', []) if holds_(c) and not any(d['Node Type'] in ('Append', 'Merge Append') and holds_(d) for d in below_(c))]
    workers_ = lambda n: sum(c.get('Workers Planned', 0) for c in below_(n)); steps_of = lambda n: ', '.join(' '.join(str(c.get(k) or '') for k in ('Node Type', 'Relation Name', 'Index Name', 'CTE Name', 'Workers Planned')).strip().replace('  ', ' ') for c in below_(n))
    bare_ = lambda v: re.sub(r'\b(InitPlan|SubPlan) [0-9]+|artifact_versions_[0-9]+', 'N', str(v))
    def ands_(v):  # the parts of a condition that stand between its outermost ANDs
        v = str(v); deep = lambda t: [sum(1 if c == '(' else -1 for c in t[:k + 1] if c in '()') for k in range(len(t))]
        while v.startswith('(') and v.endswith(')') and min(deep(v)[:-1]) > 0: v = v[1:-1]
        d = deep(v); cuts = [m.start() for m in re.finditer(' AND ', v) if d[m.start()] == 0]; return [v[a:b] for a, b in zip([0] + [c + 5 for c in cuts], cuts + [len(v)])]
    SINCE_TEST = re.compile(r"^\(?NULLIF\(.*(updated_since|created_at >= )"); holds2_ = lambda top: sum(bool(SINCE_TEST.search(a)) for n in below_(top) for k in ('Filter', 'Join Filter', 'One-Time Filter', 'Recheck Cond', 'Index Cond') if k in n for a in ands_(n[k]))
    def less_(k, v):  # a condition without the test that the newer head adds
        if k not in ('Filter', 'Join Filter', 'One-Time Filter'): return bare_(v)
        return ' AND '.join(a for a in ands_(bare_(v)) if not SINCE_TEST.search(a))
    def shape_(n, full):  # full: the texts of the conditions too
        if ispart_(n): return ('THE PART', n.get('Parent Relationship'))
        arms = {id(c) for c in arm_(n)} if n['Node Type'] in ('Append', 'Merge Append') else set()
        keys = ('Index Cond', 'Filter', 'Join Filter', 'Hash Cond', 'Merge Cond', 'Recheck Cond', 'Sort Key', 'Group Key', 'One-Time Filter')
        return (n['Node Type'], n.get('Join Type'), n.get('Strategy'), n.get('Relation Name'), n.get('Index Name'), re.sub('[0-9]+', '', n.get('Subplan Name', '')), n.get('Parent Relationship'), n.get('Workers Planned'), tuple((k, v) for k, v in ((k, less_(k, n[k])) for k in keys if k in n) if v) if full else tuple((k, '') for k in keys if k in n and less_(k, n[k])), tuple(('THE THIRD PART', n['Node Type']) if id(c) in arms else shape_(c, full) for c in n.get('Plans', [])))
    def apart_(a, b, way='the top'):  # the first step that differs
        if a == b: return None
        if a[0] != b[0] or a[0] in ('THE PART', 'THE THIRD PART') or a[:-1] != b[:-1] or len(a[-1]) != len(b[-1]): return f"below {way}: {a[0]} {(a[3] if len(a) > 3 else '') or ''} {(a[4] if len(a) > 4 else '') or ''} -> {b[0]} {(b[3] if len(b) > 3 else '') or ''} {(b[4] if len(b) > 4 else '') or ''}"
        return next((x for x in (apart_(c, d, a[5] or a[0]) for c, d in zip(a[-1], b[-1])) if x), 'somewhere')
    def outside_(top):  # the expected rows of every step outside the third part
        own = {id(d) for c in arm_(top) for d in below_(c)}; return [n.get('Plan Rows') for n in below_(top) if id(n) not in own]
    def plan_(texts, f, x, what):
        t = texts[f, 'documents-filtered' if x.get('status') or x.get('author') else what].replace(SEEN_AT, "'" + x['as_of'] + "'"); g = psql(BEGIN + f"prepare z_d{TYPES} as {t};\nexplain (format json) execute z_d({args(x)[1]});\nrollback;\n"); return json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]['Plan']
    G_ = [x for x in LIST_['no project'] if x['n'] in ('m13', 'm29', 'm57')] + [made_search(dict(query=t, sort='added'), f'g{k}', young_[k % len(young_)], False) for k, t in enumerate(('zqk29x1', 'zqk901x1 zqk902x1 zqk29x1', 'zqk903x1 zqk13x2', 'zqk904x1 zqk57x2 zqk57x3', 'zqk29x1 OR zqk57x1'), 1)]
    close_ = lambda i, n, quoted: (lambda w: (f'"{w[0]} {w[1]}" ' + ' '.join(w[2:])) if quoted else ' '.join(w))([f'zqk{i}x{j}' for j in range(1, n + 1)]); T_ = [(f't{i}.{n}{"q" if quoted else ""}', close_(i, n, quoted)) for i in (921, 922, 923, 924) for n in (5, 6) for quoted in (False, True)]; proj_ = next((x for x in young_ if args(x)[0]), young_[0])
    near_ = lambda x: dict(x, as_of=AT_.get(x['as_of'], x['as_of']) if opt.get('opens') else x['as_of']); NEWKIND_ = [near_(made_search(dict(query=t), n + ('p' if of else ''), proj_ if of else young_[0], of)) for n, t in T_ for of in (False, True)]; NEWKIND_ += [dict(x, n=f"{x['n']}-{k}", **v) for k, (w, v) in enumerate(WITH_.items()) for x in NEWKIND_[::4]]
    every_reader_ = json.loads(viewer) if isinstance(viewer, str) else dict(viewer); every_reader_['all'] = True
    SETS2_ = [('no project', LIST_['no project']), ('the projects of the list', LIST_['the projects of the list']), ('an author or a status', FILTERED_), ('the eight from 30 to 70', [near_(x) for x in G_]), ('the new kind, words that stand together', NEWKIND_), ('very common words', COMMON_), ('recorded', listed_), ('no project, a reader who sees all', [dict(x, viewer=every_reader_) for x in LIST_['no project']])]
    if opt.get('only2') == 'filtered':  # the two statements without filters are the same text at both heads: ask only what goes through the one with filters, and more of it
        for w in ('words-documents', 'documents-list'):
            if OLD_['S', w] != NEW_['S', w]: stop(f'{w} differs too: compare all sets')
        filt_ = lambda v: [dict(x, n=f"{x['n']}-f{k}", sort=w, **y) for k, (w, y) in enumerate(WITH_.items()) for x in v]; SETS2_ = [('an author or a status, no project', filt_(LIST_['no project'][::3])), ('an author or a status, the projects of the list', filt_(LIST_['the projects of the list'][::3])), ('an author or a status, very common words', filt_(COMMON_)), ('an author or a status, words that stand together', filt_([x for x in NEWKIND_ if not x.get('author') and not x.get('status')][::2])), ('an author or a status, the eight from 30 to 70', filt_([near_(x) for x in G_])), ('an author or a status, a reader who sees all', [dict(x, viewer=every_reader_) for x in filt_(LIST_['no project'][::6])])]
    if SMALL and opt.get('few'): SETS2_ = [(n, v[::int(opt['few'])]) for n, v in SETS2_]
    from concurrent.futures import ThreadPoolExecutor as Pool_; tell_ = collections.Counter(); ARMS_ = collections.Counter()
    with Pool_(2 if SMALL else 8) as pool_:
        for name, asked in SETS2_:
            jobs = [(f, x, what) for x in asked for what in (('words-documents',) if x.get('status') or x.get('author') else ('words-documents', 'documents-list')) for f in FORMS_]
            def one_(job):
                f, x, what = job; a, b, c = (plan_(t, f, x, what) for t in (OLD_, NEW_, CONTROL_)); part = sum(ispart_(n) for n in below_(b)); whole = sum(n['Node Type'].endswith('Seq Scan') and n.get('Relation Name') == 'artifact_versions' for n in below_(b)); third = arm_(b); return dict(f=f, n=x.get('n'), what=what, third=len(third), helpers=sum(map(workers_, third)), arms=(' || '.join(map(steps_of, arm_(a))), ' || '.join(map(steps_of, third))), part=part, whole=whole, steps=shape_(a, False) == shape_(b, False), texts=shape_(a, True) == shape_(b, True), apart=apart_(shape_(a, False), shape_(b, False)), control=shape_(a, False) != shape_(c, False), since=(holds2_(a), holds2_(b)), most=max((max(u, v) / max(1, min(u, v)) for u, v in zip(outside_(a), outside_(b))), default=1) if shape_(a, False) == shape_(b, False) else None, price=(a['Total Cost'], b['Total Cost']), rows=sum(u != v for u, v in zip(outside_(a), outside_(b))) if shape_(a, False) == shape_(b, False) else None)
            got = list(pool_.map(one_, jobs)); out.writelines(json.dumps(dict(kind='plansame', group=name, **{**g, 'n': g['n'] if name != 'recorded' else None})) + '\n' for g in got); out.flush()
            for f in FORMS_:
                v = [g for g in got if g['f'] == f]; print(f"SAME PLANS, {name}, {NAMES_[f]}: {len(v)} plans | the part by its index in {sum(g['part'] == 1 for g in v)}, the whole table read in {sum(g['whole'] > 0 for g in v)} | every other step the same in {sum(g['steps'] for g in v)}, and the conditions in {sum(g['texts'] for g in v)} | the third part found in {sum(g['third'] == 1 for g in v)}, with helpers in {sum(g['helpers'] > 0 for g in v)} | plans where an expected number of rows moved {sum(bool(g['rows']) for g in v)} | price, newer over timed, at most {max(g['price'][1] / max(1e-9, g['price'][0]) for g in v):.3f} | the new test stands in {sum(g['since'][1] > 0 for g in v)} plans ({sum(g['since'][0] > 0 for g in v)} before) | expected rows apart at most {max((g['most'] or 1) for g in v):.4f} times | CONTROL seen in {sum(g['control'] for g in v)}", flush=True)
                for g in [g for g in v if not g['steps'] or g['part'] != 1 or g['third'] != 1 or g['helpers']][:12]: print(f"   ANOTHER PLAN, {name}, {g['n'] if name != 'recorded' else 'a recorded one'}, {g['what']}, {NAMES_[f]}: {g['apart'] or 'only the part'} | part by its index {g['part']}", flush=True)
            tell_['all'] += len(got); tell_['same'] += sum(g['steps'] and g['texts'] and g['since'][0] == 0 and g['part'] == 1 and g['third'] == 1 and not g['helpers'] and not g['whole'] for g in got); ARMS_.update(g['arms'] for g in got); tell_['control'] += sum(g['control'] for g in got)
    for (a, b), n in ARMS_.most_common(4): print(f"   THE THIRD PART in {n} plans: {a[:600]}", flush=True); print(f"      -> {b[:600]}", flush=True)
    print(f"IN ALL: {tell_['all']} plans, as they must be {tell_['same']} | control seen in {tell_['control']}", flush=True); bad += tell_['all'] != tell_['same']
    if tell_['control'] != tell_['all']: stop('the control was not seen in every plan')
    few2_ = lambda v, n: v[::max(1, len(v) // n)][:n]; by_ = dict(SETS2_); ASKED2_ = [(k, x) for k, n in ([(k, 5) for k in by_] if opt.get('only2') else (('no project', 6), ('the projects of the list', 6), ('an author or a status', 4), ('the eight from 30 to 70', 2), ('the new kind, words that stand together', 3), ('very common words', 1), ('recorded', 4))) for x in few2_(by_[k], n)]; same2_ = rows2_ = seen2_ = could2_ = 0
    LIST2_ = 'documents-filtered' if opt.get('only2') else 'documents-list'; t = NEW_['S', LIST2_]; k = t.index('with hits as materialized'); m = re.search(r"\(\$2 = '' or (?:p\.key|a\.project_key) = \$2\)", t[k:]); LOOSE2_ = {**NEW_, ('S', LIST2_): t[:k + m.start()] + 'true' + t[k + m.end():]}
    def list2_(texts, f, x):
        global TEXT_; was, TEXT_ = TEXT_, texts
        try: return wholelist(f, x), (None if x.get('status') or x.get('author') else whole_(f, x))
        finally: TEXT_ = was
    for k, x in ASKED2_:
        b, v = list2_(OLD_, 'B', x), list2_(NEW_, 'S', x); ok = b == v and b[0] is not None; same2_ += ok; rows2_ += bool(b[0] and b[0][0] != '0')
        if args(x)[0] and b[0] and (opt.get('only2') or not x.get('status') and not x.get('author')): could2_ += 1; seen2_ += list2_(LOOSE2_, 'S', x)[0] != b[0]
        if not ok: print(f"   ANOTHER ANSWER at the newer head, {k}, {x.get('n') if k != 'recorded' else 'a recorded one'}: rows {b[0] and b[0][0]} and {v[0] and v[0][0]}", flush=True)
    print(f"ANSWERS AT THE NEWER HEAD, table full: the same as today's in {same2_} of {len(ASKED2_)}, with a row {rows2_} | CONTROL, the project untested: seen in {seen2_} of {could2_}", flush=True); bad += same2_ != len(ASKED2_)
    if not seen2_: stop('the control of the answers was not seen')
if PART_ == 'grouprule':
    G_ = [x for x in LIST_['no project'] if x['n'] in ('m13', 'm29', 'm57')] + [made_search(dict(query=t, sort='added'), f'g{k}', young_[k % len(young_)], False) for k, t in enumerate(('zqk29x1', 'zqk901x1 zqk902x1 zqk29x1', 'zqk903x1 zqk13x2', 'zqk904x1 zqk57x2 zqk57x3', 'zqk29x1 OR zqk57x1'), 1)]; G_ = [dict(x, as_of=AT_.get(x['as_of'], x['as_of'])) for x in G_]; G_ = [x for x in G_ if not opt.get('asked') or x['n'] in opt['asked'].split(',')]; G_ or stop('no such question')
    words_ = sorted({w for x in G_ for w in re.findall(r'zqk[0-9]+x[0-9]+', x['query'])}); share_of = {w: int(n) / every_ for w, n in (l.split('\t') for l in psql(f"select word, count(*) from z_places.words_filled where word = any (array[{', '.join(map(q, words_))}]) group by 1").splitlines())}
    took_ = collections.defaultdict(list); print('RULE of the architect (27884763, before these numbers): as for the eight, the new form at most 15 % slower at the middle and at the slowest, emptied and from memory; told besides: how many within 2.5 s, how many not within 15 s. Questions whose rarest word of a side stands in 30 to 70 of 100 documents: 3 of the 58, and five added from made words. One question at a time, two turns.', flush=True)
    for x in G_:
        sides_ = [min(share_of.get(w, 0) for w in re.findall(r'zqk[0-9]+x[0-9]+', t)) for t in x['query'].split(' OR ')]; print(f"GROUP QUESTION {x['n']}: {len(set(re.findall(r'zqk[0-9]+x[0-9]+', x['query'])))} words, {len(sides_)} side(s), {'with a phrase' if chr(34) in x['query'] else 'no phrase'}, the rarest word of its best side in {max(sides_):.3f} of the documents", flush=True)
    for turn_ in range(int(opt.get('turns', 2))):
        for k_, x in enumerate(G_):
            for f in ('SB' if (k_ + turn_) % 2 else 'BS'):
                for cold in (True, False):
                    if cold: emptied()
                    g = psql(BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(x)[1]});\nrollback;\n", may=True); y = None if g is None else json.loads(g)[0]; took_[f, cold, x['n']].append(float(LIMIT) * 1000 if y is None else y['Planning Time'] + y['Execution Time'])
                    out.write(json.dumps(dict(kind='grouprule', turn=turn_, n=x['n'], form=f, cold=cold, ms=took_[f, cold, x['n']][-1], cut=y is None, disk=None if y is None else y['Plan']['Shared Read Blocks'], hit=None if y is None else y['Plan']['Shared Hit Blocks'])) + '\n'); out.flush()
            v_ = lambda f, c: took_[f, c, x['n']][-1]; print(f"GROUP, turn {turn_ + 1}, question {x['n']}, ms emptied / from memory: the base {v_('B', True):.0f} / {v_('B', False):.0f}, the new statement {v_('S', True):.0f} / {v_('S', False):.0f}", flush=True)
        for cold in (True, False):
            b_, s_ = ([sum(took_[f, cold, x['n']]) / len(took_[f, cold, x['n']]) for x in G_] for f in 'BS'); kept_ = at_(s_, .5) <= 1.15 * at_(b_, .5) and max(s_) <= 1.15 * max(b_)
            print(f"GROUP RULE, {len(G_)} questions, {turn_ + 1} turn(s), {'emptied' if cold else 'from memory'}: middle, base {at_(b_, .5):.0f}, new {at_(s_, .5):.0f} ({at_(s_, .5) / at_(b_, .5):.2f}) | slowest, base {max(b_):.0f}, new {max(s_):.0f} ({max(s_) / max(b_):.2f}) | {'KEPT' if kept_ else 'BROKEN'} | within 2.5 s: base {sum(v <= 2500 for v in b_)}, new {sum(v <= 2500 for v in s_)} | not within 15 s: base {sum(v > 15000 for v in b_)}, new {sum(v > 15000 for v in s_)}", flush=True)
    for x in G_: b, v = wholelist('B', x), wholelist('S', x); print(f"GROUP ANSWER, question {x['n']}: {'not both in time' if b is None or v is None else 'THE SAME' if b == v else 'ANOTHER'}, rows {b and b[0]} and {v and v[0]}", flush=True); bad += b is not None and v is not None and b != v
if PART_ == 'commonrule':
    ten_ = [x for x in COMMON_ if x['sort'] != 'one with a rare word']; took_ = collections.defaultdict(dict); print('RULE, fixed by the architect before the base was known (888f1884): the same answers wherever both finish; the new form at most 15 % slower at the middle and at the slowest of the eight (one common word, two joined by OR), emptied and from memory; if both need more than 60 s from emptied memory, memory decides. One question at a time.', flush=True)
    for k_, x in enumerate(ten_):
        for f in ('SB' if k_ % 2 else 'BS'):
            for cold in (True, False):
                if cold: emptied()
                g = psql(BEGIN + prepared(f, x, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(x)[1]});\nrollback;\n", may=True); y = None if g is None else json.loads(g)[0]; took_[f, cold][x['n']] = float(LIMIT) * 1000 if y is None else y['Planning Time'] + y['Execution Time']
                out.write(json.dumps(dict(kind='commonrule', n=x['n'], sort=x['sort'], form=f, cold=cold, ms=took_[f, cold][x['n']], cut=y is None, disk=None if y is None else y['Plan']['Shared Read Blocks'])) + '\n'); out.flush()
        print(f"COMMON RULE, question {x['n']}, {x['sort']}, ms emptied / from memory: the base {took_['B', True][x['n']]:.0f} / {took_['B', False][x['n']]:.0f}, the new statement {took_['S', True][x['n']]:.0f} / {took_['S', False][x['n']]:.0f}", flush=True)
    for cold in (True, False):
        for name, of_ in (('the eight', [x['n'] for x in ten_ if 'both' not in x['sort']]), ('two that both must be there', [x['n'] for x in ten_ if 'both' in x['sort']])):
            b_, s_ = ([took_[f, cold][n] for n in of_] for f in 'BS'); print(f"COMMON RULE, {name}, {'emptied' if cold else 'from memory'}: middle, base {at_(b_, .5):.0f}, new {at_(s_, .5):.0f}, {at_(s_, .5) / at_(b_, .5):.2f} of it | slowest, base {max(b_):.0f}, new {max(s_):.0f}, {max(s_) / max(b_):.2f} of it | not within {LIMIT} s: base {sum(v >= float(LIMIT) * 1000 for v in b_)}, new {sum(v >= float(LIMIT) * 1000 for v in s_)}", flush=True)
    from concurrent.futures import ThreadPoolExecutor as Pool_
    with Pool_(4) as pool_: whole_lists = dict(zip([(x['n'], f) for x in ten_ for f in 'BS'], pool_.map(lambda v: wholelist(v[1], v[0]), [(x, f) for x in ten_ for f in 'BS'])))
    for x in ten_: b, v = whole_lists[x['n'], 'B'], whole_lists[x['n'], 'S']; print(f"COMMON ANSWER, question {x['n']}, {x['sort']}: {'not both in time' if b is None or v is None else 'THE SAME' if b == v else 'ANOTHER'}, rows {b and b[0]} and {v and v[0]}", flush=True); bad += b is not None and v is not None and b != v
if PART_ == 'plansof':
    want_ = opt['plansof'].split(','); got_ = [x for x in FILTERED_ if x['n'] in want_] if want_ != ['common'] else [x for x in COMMON_ if x['n'] in ('c5', 'c0', 'c8')]; print('PLANS OF', ', '.join(f"{x['n']} ({x['sort']})" for x in got_), flush=True)
    if want_ != ['common'] and len(got_) != len(want_): stop('a question is not there')
    plans_(got_)
if PART_ in ('all', 'filters', 'speed') and 'filters' in SETS_:
    name = 'an author or a status'
    for k in range(2 if COLD_ else 0): [run_(f, FILTERED_, name) for f in TURNS_[k]]
    for f in EACH_: run_(f, FILTERED_, name, cold=False, counts=False)
    for k in range(1 if COLD_ else PER): [(run_(f, FILTERED_, name, cold=False, counts=False), run_(f, FILTERED_, name, cold=False)) for f in TURNS_[k % 4]]
    for cold in ((True, False) if COLD_ else (False,)):
        for w in WITH_:
            i_ = [i for i, x in enumerate(FILTERED_) if x['sort'] == w]; print(f"WITH {w}, {'emptied' if cold else 'in memory'}, middle and largest ms: " + ' | '.join(f"{NAMES_[f]} {at_([v[i] for i in i_], .5):.0f} {max(v[i] for i in i_):.0f}" for f in 'SHVB' if f in SIDES_ for v in [list_(f, name, cold, len(FILTERED_))]), flush=True)
        rule_(name, FILTERED_, cold)
if PART_ in ('all', 'common'):
    for f in 'SB':
        run_(f, COMMON_, 'common words')
        for sort in dict.fromkeys(x['sort'] for x in C_): print(f"  COMMON, {NAMES_[f]}, emptied, {sort}: " + ' '.join(f"{held_['common words', f, True][0][i]['ms']:.0f}" for i, r in enumerate(COMMON_) if r['sort'] == sort) + ' ms', flush=True)
# THE WHOLE STATEMENT ALONE
if PART_ == 'whole':
    for name, asked in LIST_.items():
        n_ = collections.Counter()
        for r in asked:
            x = whole_('B', r)
            for f in 'SVH':
                y = whole_(f, r); n_[f] += x == y
                if x != y and x and y: print(f"   ANOTHER WHOLE, question {r['n']}, {NAMES_[f]}: " + ', '.join(f'{w}: {len(set(u) - set(v))} gone, {len(set(v) - set(u))} new' for w, u, v in zip(('kept', 'bounds', 'documents', 'others'), x, y) if u != v), flush=True)
        print(f"THE WHOLE STATEMENT, {name}: {len(asked)} asked, the same four parts as the base: " + ', '.join(f'{NAMES_[f]} {n_[f]}' for f in 'SVH'), flush=True); bad += any(n_[f] != len(asked) for f in 'SVH')
# THE ANSWERS
if PART_ in ('all', 'answers'):
    tell_ = collections.Counter()
    for name, asked, forms in (('made', LIST_['no project'], 'SVH'), ('made, with projects', LIST_['the projects of the list'], 'SVH'), ('an author or a status', FILTERED_, 'SVH'), ('common', COMMON_, 'S'), ('recorded', listed_, 'S')):
        for r in asked:
            b = wholelist('B', r); tell_[name, 'asked'] += 1; tell_[name, 'cut'] += b is None; tell_[name, 'with a row'] += bool(b and b[0] != '0')
            for f in forms: v = wholelist(f, r); tell_[name, f] += v is not None and v == b; tell_[name, f + ' another'] += v is not None and b is not None and v != b; tell_[name, f + ' cut'] += v is None
            if name.startswith('made'): x, y = whole_('B', r), whole_('S', r); tell_[name, 'whole'] += x == y; x != y and x and y and print(f"   ANOTHER WHOLE, question {r['n']}: " + ', '.join(f'{w}: {len(set(u) - set(v))} gone, {len(set(v) - set(u))} new' for w, u, v in zip(('kept', 'bounds', 'documents', 'others'), x, y) if u != v), flush=True); tell_[name, 'whole with a row'] += bool(x and x[0])
            if name == 'made' and r['phrase'] and b: tell_['K', 'asked'] += 1; tell_['K', 'seen'] += wholelist('K', r) != b
            if name == 'made, with projects' and args(r)[0] and b: tell_['L', 'asked'] += 1; tell_['L', 'seen'] += wholelist('L', r) != b
        print(f"THE SAME ANSWERS as the base, {name}: asked {tell_[name, 'asked']}, with a row {tell_[name, 'with a row']}, the base cut at {LIMIT} s {tell_[name, 'cut']} | " + ', '.join(f"{NAMES_[f]}: the same {tell_[name, f]}, another {tell_[name, f + ' another']}, cut {tell_[name, f + ' cut']}" for f in forms) + (f" | the whole statement's four parts the same {tell_[name, 'whole']}, with a row {tell_[name, 'whole with a row']}" if name.startswith('made') else ''), flush=True); bad += any(tell_[name, f + ' another'] for f in forms) or name.startswith('made') and tell_[name, 'whole'] != tell_[name, 'asked']
    print(f"CONTROLS, seen as another answer: the phrase untested {tell_['K', 'seen']} of {tell_['K', 'asked']}, the project untested {tell_['L', 'seen']} of {tell_['L', 'asked']}", flush=True)
    if not tell_['K', 'seen'] or not tell_['L', 'seen']: stop('a control was not seen')
if VERSION_: psql('drop index if exists public.artifact_versions_number_time;'); print('THE VERSION INDEX is dropped', flush=True)
print('ENDED', 'with a broken rule or another answer' if bad else 'with every rule kept', flush=True); sys.exit(0)
