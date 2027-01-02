"""pair-index-read.py <list> <folder> db= [turns=5]: how long one reading of the index of word pairs takes for the number -1, which every version of an issue has, and beside it for a pair that hardly any text has. Only the reading of the index counts (its own line in the plan); one row of the table is fetched after it. Memory emptied once, then again and again from memory."""
import json, os, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL'])
def psql(text):
    g = subprocess.run(['psql', U.urlunsplit(p._replace(path='/' + opt['db'])), '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:300].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
def nodes(n): return [n] + [m for c in n.get('Plans', []) for m in nodes(c)]
print('JIT', psql('show jit'), '| shared_buffers', psql('show shared_buffers'), '| the index', psql("select pg_size_pretty(pg_relation_size('public.search_text_versions_word_pairs'))"), flush=True)
issues = int(psql("select count(*) from public.search_text_versions where kind = 'issue'")); print('VERSIONS OF ISSUES', f'{issues:,}', flush=True)
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where e.extname = 'pg_buffercache'")
if not where: psql('create extension pg_buffercache;'); where = 'public'
at = lambda v: sorted(v)[len(v) // 2]; bad = 0
for name, number in (('every issue', -1), ('hardly a text', 4194303)):
    took = {True: [], False: []}
    for turn in range(int(opt.get('turns', '5')) * 2):
        cold = turn < int(opt.get('turns', '5'))
        if cold: psql(f'checkpoint; select count(*) from (select {where}.pg_buffercache_evict_all()) x;')
        x = json.loads(psql(f"begin read only; set local enable_seqscan = off; set local enable_indexscan = off; explain (analyze, buffers, format json) select 1 from public.search_text_versions v where public.word_pairs(v.search, v.kind) @> '{{{number}}}'::integer[] limit 1; rollback;"))[0]
        k = [n for n in nodes(x['Plan']) if n.get('Index Name') == 'search_text_versions_word_pairs']
        if len(k) != 1: print('PROVES NOTHING: the index was not read once but', len(k), 'times'); sys.exit(2)
        k = k[0]; took[cold].append((k['Actual Total Time'], k['Actual Rows'], k['Shared Hit Blocks'] + k['Shared Read Blocks'], k['Shared Read Blocks']))
    for cold in (True, False): v = took[cold]; print(f"READING THE INDEX, {name}, {'memory emptied' if cold else 'from memory'}: {at([a[0] for a in v]):.1f} ms, each " + ' '.join(f'{a[0]:.1f}' for a in v) + f" | rows {v[0][1]:,.0f}, pages {v[0][2]}, from disk {at([a[3] for a in v])}", flush=True)
    bad |= number == -1 and took[False][0][1] != issues
LIST = {str(x['n']): x['query'] for x in json.load(open(sys.argv[1]))} if opt.get('searches') else {}
for number in (opt['searches'].split(',') if opt.get('searches') else []):
    q = "websearch_to_tsquery('english', '" + LIST[number].replace("'", "''") + "')"
    for name, more in (('the index of words alone', ''), ('with the index of pairs, every issue', " and public.word_pairs(v.search, v.kind) @> '{-1}'::integer[]")):
        took = {True: [], False: []}
        for turn in range(int(opt.get('turns', '5')) * 2):
            cold = turn < int(opt.get('turns', '5'))
            if cold: psql(f'checkpoint; select count(*) from (select {where}.pg_buffercache_evict_all()) x;')
            x = json.loads(psql(f"begin read only; set local enable_seqscan = off; set local enable_indexscan = off; explain (analyze, buffers, format json) select count(*) from public.search_text_versions v where v.search @@ {q} and v.kind = 'issue'{more}; rollback;"))[0]; n = nodes(x['Plan'])
            one = lambda what: sum(k['Actual Total Time'] * k['Actual Loops'] for k in n if what(k)); took[cold].append((x['Execution Time'], one(lambda k: k.get('Index Name') == 'search_text_versions_search'), one(lambda k: k.get('Index Name') == 'search_text_versions_word_pairs'), one(lambda k: k['Node Type'] == 'BitmapAnd'), one(lambda k: k['Node Type'] == 'Bitmap Heap Scan'), sum(k['Actual Rows'] for k in n if k['Node Type'] == 'Bitmap Heap Scan')))
        for cold in (True, False): v = took[cold]; m = [at([a[i] for a in v]) for i in range(5)]; print(f"SEARCH {number}, issues only, {name}, {'memory emptied' if cold else 'from memory'}: whole {m[0]:.1f} ms | the index of words {m[1]:.1f}, the index of pairs {m[2]:.1f}, both joined {m[3]:.1f}, the table's texts opened and tested {m[4] - max(m[3], m[1]):.1f} | issues left {v[0][5]:,.0f} | each " + ' '.join(f'{a[0]:.0f}' for a in v), flush=True)
print('THE ROWS ARE THE VERSIONS OF ISSUES' if not bad else 'THE ROWS ARE NOT THE VERSIONS OF ISSUES', flush=True); sys.exit(0)
