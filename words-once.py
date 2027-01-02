"""words-once.py: run by words2.py (then=words-once.py), after its set-up. The different recorded past-time searches that include documents, each asked ONCE, five at once, from emptied memory: today's form (B) and the form of the load test (load=F). It shows what the load test cannot, since that one repeats ten searches whose pages stay in memory.
Rule, fixed before its numbers: F is not slower than B in the middle and for 95 of 100. If hardly anything came from disk, the run says nothing.
Two passes of each form (B F F B); the first pass of each decides, the second shows how far the times move by themselves. The same order of the searches each time, drawn with the seed 7377."""
import random
NEW = opt.get('load', 'F'); MOST_ = int(opt.get('searches', 300)); chosen = {}
for r in want: chosen.setdefault((r['query'], r['target'], r['as_of']), r)
asked = list(chosen.values()); random.Random(7377).shuffle(asked); asked = asked[:MOST_]
for r in asked: r['T'] = psql(BEGIN + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect querytree(q.tsq) = 'T' from q;\nexecute z_d({args(r)[1]});\nrollback;\n").strip() == 't'
words_ = collections.Counter(w for r in asked for w in set(re.findall(r'[a-z0-9]+', r['query'].lower())))
print(f"DIFFERENT SEARCHES: {len(asked)} of {len(want)} recorded ones that include documents, {len({r['query'] for r in asked})} different texts, {len(words_)} different words, {sum(v == 1 for v in words_.values())} of them in one search only, the most used one in {max(words_.values())}; {sum(bool(args(r)[0]) for r in asked)} name a project, {len({args(r)[0] for r in asked})} different ones", flush=True)
if len(words_) < 100 or len(asked) < int(opt.get('fewest', 50)): stop('too few different words or searches')
psql('create schema if not exists z_places;'); where_ = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'").strip()
if not where_: psql('create extension pg_buffercache schema z_places;'); where_ = 'z_places'
if psql('show debug_io_direct').strip() != 'data' and opt.get('small') != 'yes': stop('the reads are not direct, so the machine would keep the pages')
def emptied():
    psql('checkpoint;'); said = psql(f"select {where_}.pg_buffercache_evict_all();").strip(); held = int(psql(f"select count(*) from {where_}.pg_buffercache where relfilenode is not null and reldatabase = (select oid from pg_database where datname = current_database())").strip()); return held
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
first = {}
for f, pass_ in (('B', 1), (NEW, 1), (NEW, 2), ('B', 2)): first.setdefault(f, run_(f, pass_))
differ = rows__ = 0
for i, r in enumerate(asked):
    a, b = listed('A', r), listed(NEW, r)
    if a is None or b is None: answers['cut'] = answers.get('cut', 0) + 1; continue
    differ += a != b; rows__ += a.count('\n') > 0 or bool(a.strip()); answers['both'] = answers.get('both', 0) + 1
print(f"THE SAME ANSWERS: {answers.get('both', 0) - differ} of {answers.get('both', 0)}, {rows__} of them with a row, {answers.get('cut', 0)} cut for their time", flush=True); bad += differ
if opt.get('either') != 'no':  # a small "or" is an ordinary word to the program; only OR is the sign, and the made searches of words2.py were written with the small one
    last_ = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents").strip(); most_ = psql("select project_key from z_places.documents group by 1 order by count(*) desc limit 1").strip()
    some_ = [l.split('\t') for l in psql("""select (array_agg(a.w order by md5(a.w)))[1], (array_agg(a.w order by md5(a.w)))[2], (array_agg(a.w order by md5(a.w)))[3], (select x.lexeme || ' ' || y.lexeme from unnest(d.search) x, unnest(x.positions) p, unnest(d.search) y where p + 1 = any(y.positions) and x.lexeme ~ '^[a-z]{3,}$' and y.lexeme ~ '^[a-z]{3,}$' order by md5(x.lexeme || y.lexeme) limit 1)
 from (select artifact_id, search from z_places.documents where length(search) > 50 order by md5(artifact_id::text || 'either') limit 24) d cross join lateral (select lexeme as w from unnest(d.search) where lexeme ~ '^[a-z]{3,}$') a group by d.artifact_id, d.search""").splitlines() if l.count('\t') == 3]
    tally = collections.Counter(); wrong_ = 0
    for i, (x, y, z, pair) in enumerate(some_):
        other = some_[(i + 1) % len(some_)]
        for text in (f'{x} OR {other[0]}', f'"{pair}" OR {other[1]}', f'{y} OR "{other[3]}"', f'{x} {y} OR {other[2]} -{z}', f'{other[0]} OR {y} OR {z}', f'{x} OR -{z}' if i < 2 else f'{x} or {other[0]}'):
            for project in ('', most_):
                r = dict(query=text, target='/x?q=x' + ('&project=' + U.quote(project) if project else ''), as_of=last_); r['T'] = psql(BEGIN + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect querytree(q.tsq) = 'T' from q;\nexecute z_d({args(r)[1]});\nrollback;\n").strip() == 't'
                a, b = listed('A', r), listed(NEW, r)
                if a is None or b is None: tally['cut'] += 1; continue
                sort_ = 'with OR' if ' OR ' in text else 'with a small or'; tally[sort_] += 1; tally[sort_ + ', with a row'] += bool(a.strip()); wrong_ += a != b
    print('MADE SEARCHES WITH OR, rows, ranks and order as today in', tally['with OR'] + tally['with a small or'] - wrong_, 'of', tally['with OR'] + tally['with a small or'], '|', dict(tally), flush=True); bad += wrong_
    if tally['with OR, with a row'] < 20: print('THE SEARCHES WITH OR PROVE LITTLE: too few with a row')
mid = {f: S.median(first[f][0]) for f in first}; top_ = {f: at_(first[f][0], .95) for f in first}; enough = {f: sum(d >= 100 for d in first[f][1]) for f in first}
ok_ = mid[NEW] <= mid['B'] and top_[NEW] <= top_['B']
print(f"{NEW} FROM EMPTIED MEMORY: {'NOT SLOWER' if ok_ else 'SLOWER'} | middle {mid[NEW]:.0f} ms against {mid['B']:.0f}, 95 of 100 within {top_[NEW]:.0f} against {top_['B']:.0f}", '| IT SAYS NOTHING: fewer than a quarter of the searches read 100 blocks or more from disk in both forms' if max(enough.values()) * 4 < len(asked) else '', flush=True)
