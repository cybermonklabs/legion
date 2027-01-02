"""words-filled.py: run by words2.py (then=words-filled.py), after its set-up. The form of the load test (F) over two tables with the same rows: z_places.document_words, whose index was built over finished rows, and z_places.words_filled, whose index stood there while the documents came one after another (H, a letter that the set-up measures in the same way as F).
The different recorded past-time searches that include documents, each once, five at once, from emptied memory, in the order F H H F F H; then single words that stand in <common=10000,66000> documents, as far as the recorded searches reach, and the commonest words of all.
Rule of the architect, fixed before the numbers: GOOD if the filled index keeps 1 s for 95 of 100, for the recorded searches and for the common words, with the same answers. The searches that ask a day or more back are shown apart: their time goes into older versions, which neither table holds, so they cannot judge the index. The commonest words have no limit."""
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
made_ = psql("select pg_get_functiondef('z_places.words_by_document_1000(text[])'::regprocedure)"); assert made_.count('z_places.document_words') == 1 and made_.count('words_by_document_1000') == 1
psql(made_.replace('z_places.document_words', 'z_places.words_filled').replace('words_by_document_1000', 'words_by_document_filled') + ';'); FORM['H'] = FORM['F'].replace('words_by_document_1000', 'words_by_document_filled'); assert FORM['H'] != FORM['F']
print('WHO MAY RUN IT, both:', psql("select string_agg(proname || ' ' || coalesce(proacl::text, 'all'), ' | ' order by proname) from pg_proc where proname in ('words_by_document_1000', 'words_by_document_filled')").strip(), flush=True)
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
def both(title, kind, asked_):
    global asked; asked = asked_; V = collections.defaultdict(list)
    for pass_, f in enumerate('FHHFFH'): run_(f, pass_ + 1); got = held_[-1][2]; V[f].append({i: x for i, x in got.items()})
    parts = {'all': list(range(len(asked)))}
    if kind == 'recorded': young = [i for i, r in enumerate(asked) if ago(r['as_of']) < 86400]; parts = {'less than a day back': young, 'a day or more back': [i for i in parts['all'] if i not in set(young)], **parts}
    for name, which in parts.items():
        if not which: continue
        say = []
        for f in 'FH':
            v = [S.median(V[f][t][i]['ms'] for t in range(3)) for i in which]; b = [S.median(V[f][t][i]['blocks'] or 0 for t in range(3)) for i in which]; d = [S.median(V[f][t][i]['disk'] or 0 for t in range(3)) for i in which]
            say.append((S.median(v), at_(v, .95), max(v), sum(b), sum(d))); print(f"  {title}, {name}, {len(which)} searches, {'built' if f == 'F' else 'filled'}: middle {say[-1][0]:.0f} ms, 95 of 100 within {say[-1][1]:.0f}, largest {say[-1][2]:.0f} | blocks {say[-1][3]:.0f}, from disk {say[-1][4]:.0f}", flush=True)
        print(f"FILLED OVER BUILT, {title}, {name}: middle {say[1][0] / say[0][0]:.2f}, 95 of 100 {say[1][1] / say[0][1]:.2f}, blocks {say[1][3] / max(1, say[0][3]):.2f}" + ('' if name != 'less than a day back' and title != 'common words' else f" | THE FILLED INDEX {'KEEPS' if say[1][1] <= 1000 else 'DOES NOT KEEP'} 1 s for 95 of 100"), flush=True)
    for i, r in enumerate(asked):
        a, b = listed('F', r), listed('H', r)
        if a is None or b is None: answers['cut'] = answers.get('cut', 0) + 1
        else: answers['both'] = answers.get('both', 0) + 1; answers['differ'] = answers.get('differ', 0) + (a != b); answers['rows'] = answers.get('rows', 0) + bool(a.strip())
mine_ = asked; both('recorded', 'recorded', mine_)
now_ = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents").strip()
lo_, hi_ = (int(x) for x in opt.get('common', '10000,66000').split(',')); every_ = [l.split('\t') for l in psql("set max_parallel_workers_per_gather = 8; select word, count(*) from z_places.document_words where word ~ '^[a-z]{3,}$' group by word having count(*) >= " + str(lo_) + " order by 2 desc, 1").splitlines()]
def one_word(some):
    made2 = []
    for w, c in some:
        r = dict(query=w, target='/x?q=x', as_of=now_, n='w' + w, kinds='all', T=False)
        if psql(f"select websearch_to_tsquery('english', '{w}')::text").strip() == f"'{w}'": made2.append((r, int(c)))
    return made2
def spread(some, n): return some if len(some) <= n else [some[round(k * (len(some) - 1) / (n - 1))] for k in range(n)]
group_ = spread(one_word(spread([x for x in every_ if int(x[1]) <= hi_], 120)), 40); top__ = one_word([x for x in every_ if int(x[1]) > hi_][:60])[:20]
for title, some in (('common words', group_), ('the commonest words, no limit set', top__)):
    if not some: print('NO WORDS for', title, flush=True); continue
    print(f"{title.upper()}: {len(some)}, in {min(c for _, c in some)} to {max(c for _, c in some)} documents each, every project, the newest moment", flush=True); both(title, 'made', [r for r, _ in some])
    if title != 'common words': print('TODAY\'S FORM (B) once, the same searches, no limit set:', flush=True); run_('B', 7)
print('THE SAME ANSWERS over both tables:', answers.get('both', 0) - answers.get('differ', 0), 'of', answers.get('both', 0), '|', answers.get('rows', 0), 'with a row, cut', answers.get('cut', 0), flush=True); bad += answers.get('differ', 0)
