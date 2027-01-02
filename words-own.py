"""words-own.py: run by words2.py (then=words-own.py), after words-fill.py. The function of pull request 21899 itself, dispatch_document_words (words-own.sql, only the names of the tables changed), over the table that was filled document by document, as a request calls it: with the role dispatch_app and an open viewer. Without an index on words_no (n), and with a plain one built afterwards (i). Beside it the form of the load test over the same table, without the index (H).
Three groups: rare words, in 2 to 99 documents; common words, in <common=10000,66000>; the recorded searches of less than a day. Each group in the order H n i i n H n i, five at once, from emptied memory each time.
Rules of the architect, fixed before the numbers: the index comes if the rare words get faster and no group gets more than 10 % slower for 95 of 100. And the function keeps 1 s for 95 of 100 without the index, for the common words and the recorded searches."""
import random
NEW = opt.get('load', 'F'); MOST_ = int(opt.get('searches', 300)); chosen = {}
for r in want: chosen.setdefault((r['query'], r['target'], r['as_of']), r)
asked = list(chosen.values()); random.Random(7377).shuffle(asked); asked = asked[:MOST_]
for r in asked: r['T'] = psql(BEGIN + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect querytree(q.tsq) = 'T' from q;\nexecute z_d({args(r)[1]});\nrollback;\n").strip() == 't'
words_ = collections.Counter(w for r in asked for w in set(re.findall(r'[a-z0-9]+', r['query'].lower())))
print(f"DIFFERENT SEARCHES: {len(asked)} of {len(want)} recorded ones that include documents, {len({r['query'] for r in asked})} different texts, {len(words_)} different words, {sum(v == 1 for v in words_.values())} of them in one search only, the most used one in {max(words_.values())}; {sum(bool(args(r)[0]) for r in asked)} name a project, {len({args(r)[0] for r in asked})} different ones", flush=True)
if (len(words_) < 100 and opt.get('small') != 'yes') or len(asked) < int(opt.get('fewest', 50)): stop('too few different words or searches')
psql('create schema if not exists z_places;'); where_ = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'").strip()
if not where_: psql('create extension pg_buffercache schema z_places;'); where_ = 'z_places'
if psql('show debug_io_direct').strip() != 'data' and opt.get('small') != 'yes': stop('the reads are not direct, so the machine would keep the pages')
def emptied():
    psql('checkpoint;'); said = psql(f"select {where_}.pg_buffercache_evict_all();").strip(); held = int(psql(f"select count(*) from {where_}.pg_buffercache where relfilenode is not null and reldatabase = (select oid from pg_database where datname = current_database())").strip()); return held
made_ = psql("select pg_get_functiondef('z_places.words_by_document_1000(text[])'::regprocedure)"); assert made_.count('z_places.document_words') == 1
psql(made_.replace('z_places.document_words', 'z_places.words_filled').replace('words_by_document_1000', 'words_by_document_filled') + ';')
own_ = open(os.path.join(HERE, 'words-own.sql')).read()
for a, b in (('public.dispatch_document_words(', 'z_places.dispatch_document_words('), ('public.document_search ', 'z_places.documents '), ('public.document_words ', 'z_places.words_filled ')):
    if own_.count(a) != 1: stop('words-own.sql is another: ' + a)
    own_ = own_.replace(a, b)
body_ = own_[own_.index('$$') + 2:own_.rindex('$$')]; assert body_.count('any(words)') == 1
if psql("select count(*) from pg_roles where rolname = 'dispatch_app'").strip() != '1': psql('create role dispatch_app nologin; grant usage on schema public to dispatch_app; grant select on all tables in schema public to dispatch_app; grant execute on all functions in schema public to dispatch_app;'); print('THE ROLE dispatch_app was made here', flush=True)
psql('drop function if exists z_places.dispatch_document_words(text[]);' + own_ + 'grant usage on schema z_places to dispatch_app; grant select on all tables in schema z_places to dispatch_app; drop index if exists z_places.documents_by_words_no;')
FORM['H'] = FORM['F'].replace('words_by_document_1000', 'words_by_document_filled'); FORM['P'] = FORM['F'].replace('words_by_document_1000', 'dispatch_document_words'); assert FORM['H'] != FORM['F'] != FORM['P']
BEGIN += "set local dispatch.viewer_open = 'true';\nset local dispatch.viewer_person = 'alice';\nset local role dispatch_app;\n"
print('AS A REQUEST:', psql(BEGIN + "select public.dispatch_request_role(), public.dispatch_viewer_open(), current_user;\nrollback;").strip(), '| documents behind', psql('select count(*) from z_places.documents where words_version is distinct from number').strip(), flush=True)
held_, answers = [], {}
def run_(f, pass_):
    left = emptied(); todo = list(enumerate(asked)); got = {}; lock = threading.Lock()
    def one_():
        while True:
            with lock:
                if not todo: return
                i, r = todo.pop(0)
            x = psql(BEGIN + prepared(f, r, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
            if x is None: got[i] = dict(ms=float(LIMIT) * 1000, disk=None, blocks=None); continue
            x = json.loads(x)[0]; top = x['Plan']; got[i] = dict(ms=x['Planning Time'] + x['Execution Time'], disk=top['Shared Read Blocks'], blocks=top['Shared Hit Blocks'] + top['Shared Read Blocks'])
    began = time.time(); T = [threading.Thread(target=one_) for _ in range(5)]; [t.start() for t in T]; [t.join() for t in T]
    if len(got) != len(asked): stop('a search failed')
    for i, x in got.items(): out.write(json.dumps(dict(kind='once', form=f, turn=pass_, search=i, n=asked[i]['n'], **x)) + '\n')
    out.flush(); v = [x['ms'] for x in got.values()]; disk = [x['disk'] or 0 for x in got.values()]; held_.append((f, pass_, got))
    print(f"ONCE {f}, pass {pass_}, {left} blocks in memory before it: {len(v)} searches in {time.time() - began:.0f} s | middle {S.median(v):.0f} ms, 95 of 100 within {at_(v, .95):.0f}, 99 within {at_(v, .99):.0f}, largest {max(v):.0f}, over 1 s {sum(y > 1000 for y in v)}, cut for their time {sum(x['disk'] is None for x in got.values())} | blocks from disk: middle {S.median(disk):.0f}, all together {sum(disk)} of {sum(x['blocks'] or 0 for x in got.values())}; {sum(d >= 100 for d in disk)} searches read 100 or more", flush=True)
    return v, disk
at_ = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]
import datetime
when_ = lambda t: datetime.datetime.fromisoformat(t.replace('Z', '+00:00')); MOMENT = when_(opt.get('moment', '2026-11-24T13:41:25.812227Z')); ago = lambda t: (MOMENT - when_(t)).total_seconds()
late_ = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents").strip()
print(f"AGES: counted back from {MOMENT:%d %B %H:%M:%S}; the newest document is {ago(late_):.0f} s before it, the searches ask for {min(ago(r['as_of']) for r in asked):.0f} s to {max(ago(r['as_of']) for r in asked) / 86400:.0f} days before it; less than a day: {sum(ago(r['as_of']) < 86400 for r in asked)} of {len(asked)}", flush=True)
if not any(ago(r['as_of']) < 86400 for r in asked): stop('no search asks less than a day back')
def one_word(some):
    made2 = []
    for w, c in some:
        r = dict(query=w, target='/x?q=x', as_of=now_, n='w' + w, kinds='all', T=False)
        if psql(f"select websearch_to_tsquery('english', '{w}')::text").strip() == f"'{w}'": made2.append((r, int(c)))
    return made2
def spread(some, n): return some if len(some) <= n else [some[round(k * (len(some) - 1) / (n - 1))] for k in range(n)]
INDEX_ = lambda on: psql('create index if not exists documents_by_words_no on z_places.documents (words_no);' if on else 'drop index if exists z_places.documents_by_words_no;')
def shape_(r):
    lex = psql(f"select array_agg(distinct replace(m[1], repeat(chr(39), 2), chr(39)))::text from regexp_matches(querytree(websearch_to_tsquery('english', {q(r['query'])})), '''((?:[^'']|'''')*)''', 'g') m").strip()
    x = psql(BEGIN + 'explain (analyze, buffers, timing off, format json) ' + body_.replace('any(words)', f"any({q(lex)}::text[])") + ';\nrollback;\n', may=True)
    return 'cut for its time' if x is None else ' > '.join(f"{n['Node Type']}{' ' + n.get('Index Name', n.get('Relation Name', '')) if n.get('Index Name') or n.get('Relation Name') else ''} {n['Plan Rows']}/{n['Actual Rows'] * n['Actual Loops']:.0f}" for n in nodes(json.loads(x)[0]['Plan']))
NAMES_ = {'H': 'my form, no index', 'n': 'its function, no index', 'i': 'its function, with the index'}; verdict = {}
def group(title, asked_):
    global asked; asked = asked_; V = collections.defaultdict(list)
    for pass_, w in enumerate('HniinHni'): INDEX_(w == 'i'); run_('H' if w == 'H' else 'P', pass_ + 1); V[w].append(held_[-1][2])
    for w in 'ni': INDEX_(w == 'i'); print(f"  PLAN, {title}, {NAMES_[w]}, the middle search of the group, rows expected/found:", shape_(asked[len(asked) // 2]), flush=True)
    INDEX_(False); say = {}
    for w in 'Hni':
        m = lambda key: [S.median(t[i][key] or 0 for t in V[w]) for i in range(len(asked))]; v = m('ms'); say[w] = (S.median(v), at_(v, .95)); print(f"  {title}, {len(asked)} searches, {NAMES_[w]}: middle {say[w][0]:.0f} ms, 95 of 100 within {say[w][1]:.0f}, largest {max(v):.0f} | blocks, middle {S.median(m('blocks')):.0f}, from disk {S.median(m('disk')):.0f}", flush=True)
    verdict[title] = say; print(f"{title.upper()}: with the index against without it: middle {say['i'][0] / say['n'][0]:.2f}, 95 of 100 {say['i'][1] / say['n'][1]:.2f} | its function against my form: middle {say['n'][0] / say['H'][0]:.2f}, 95 of 100 {say['n'][1] / say['H'][1]:.2f}", flush=True)
    for i, r in enumerate(asked):
        a = listed('H', r); b = listed('P', r); INDEX_(True); c = listed('P', r); INDEX_(False)
        if None in (a, b, c): answers['cut'] = answers.get('cut', 0) + 1
        else: answers['both'] = answers.get('both', 0) + 1; answers['differ'] = answers.get('differ', 0) + (not a == b == c); answers['rows'] = answers.get('rows', 0) + bool(a.strip())
now_ = late_; young_ = [r for r in asked if ago(r['as_of']) < 86400]
def words_in(lo, hi, order, most): return [l.split('\t') for l in psql(f"set max_parallel_workers_per_gather = 8; select word, count(*) from z_places.words_filled where word ~ '^[a-z]{{3,}}$' group by word having count(*) between {lo} and {hi} order by {order} limit {most}").splitlines()]
lo_, hi_ = (int(x) for x in opt.get('common', '10000,66000').split(',')); rare_ = one_word(words_in(2, 99, "md5(word || '7377')", 200))[:40]; group_ = spread(one_word(spread(words_in(lo_, hi_, '2 desc, 1', 100000), 120)), 40)
for title, some in (('rare words', rare_), ('common words', group_)): print(f"{title.upper()}: {len(some)}, in {min(c for _, c in some)} to {max(c for _, c in some)} documents each", flush=True); group(title, [r for r, _ in some])
group('recorded, less than a day back', young_)
print('THE SAME ANSWERS, my form, the function without and with the index:', answers.get('both', 0) - answers.get('differ', 0), 'of', answers.get('both', 0), '|', answers.get('rows', 0), 'with a row, cut', answers.get('cut', 0), flush=True); bad += answers.get('differ', 0)
faster = all(verdict['rare words']['i'][k] < verdict['rare words']['n'][k] for k in (0, 1)); slower = [t for t, s_ in verdict.items() if s_['i'][1] > 1.10 * s_['n'][1]]
print('THE INDEX ON words_no', 'COMES' if faster and not slower else 'DOES NOT COME', '| rare words faster in the middle and for 95 of 100:', 'yes' if faster else 'NO', '| more than 10 % slower for 95 of 100:', ', '.join(slower) or 'none', flush=True)
print('THE FUNCTION WITHOUT THE INDEX KEEPS 1 s for 95 of 100:', ' | '.join(f"{t}: {'yes' if s_['n'][1] <= 1000 else 'NO'}" for t, s_ in verdict.items() if t != 'rare words'), flush=True)
