"""phrase-count.py <replay.json> <out dir> db=<database> sql=<file of production's statement> [dsn=] [most=<searches, all>]: for each recorded search with a phrase in quotes, how many texts an index of neighbouring words would spare. Counts alone, no clock; only the number of a search is printed.
For comments, issues, asks and messages:
brought   versions that the word index brings: they hold every word of the query, whenever they stood
stood     of them those that stood at the past time (a)
asked     of those the ones of the kinds and the project that the search asks for: today each of them is opened
pairs     of those the ones that an index of neighbours leaves: comments, asks and messages that hold each pair of neighbouring words, and every issue
match     of those the ones that match the whole query (b)
specs     of the asked ones the replaced versions of issues whose spec is read beside them (c)
A text that matches without its pairs would be a lost answer: 1. CONTROL: with the two words of each pair the other way round, answers must be lost; 2 if none is."""
import json, os, re, subprocess, sys, urllib.parse as U
opt = dict(x.split('=', 1) for x in sys.argv[3:]); rows = json.load(open(sys.argv[1])); MARK = '2026-12-31T12:00:00.000000Z'
dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']; STATEMENT = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), opt['sql'])).read()
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def sure(sql):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=sqlstate'], input=sql, capture_output=True, text=True, timeout=3600)
    if got.returncode: stop('the database refuses with ' + str((re.search(r'ERROR:\s+(\w{5})', got.stderr) or [0, '?'])[1]))
    return [l.split('\t') for l in got.stdout.splitlines() if l]
lit = lambda v: "'" + v.replace("'", "''") + "'"; END = 'status_comment_versions as materialized ('
if STATEMENT.count(END) != 1 or STATEMENT.count(MARK) != 4: stop('the statement has another form')
HEAD = STATEMENT[:STATEMENT.index(END)].rstrip().rstrip(','); TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'; VIEWER = lit(json.dumps(dict(all=True, open=True, private=False, sees=[])))
SET = "begin transaction isolation level repeatable read, read only; set local jit = off; set local work_mem = '512MB'; set local max_parallel_workers_per_gather = 6; set local plan_cache_mode = force_custom_plan;\n"
run = lambda query, project, at, body: f"prepare z_c{TYPES} as {HEAD.replace(MARK, at)} {body};\nexecute z_c({lit(query)}, {lit(project)}, 100, {lit(query)}, '{{}}', '', '', null, null, {VIEWER});\n"
TOKEN = re.compile(r"\s*('(?:[^']|'')*'(?::[*A-D]+)?|<->|<\d+>|[&|!()])")
def split(text):  # the wanted words and pairs of each side of the query's ORs; None where today's way stays
    t, at = [], 0
    while at < len(text.rstrip()):
        m = TOKEN.match(text, at)
        if not m: return None
        t.append(m[1]); at = m.end()
    kept, i = [], 0
    while i < len(t):
        if t[i] == '!':
            i += 1
            if t[i] == '(':
                deep = 1
                while deep: i += 1; deep += (t[i] == '(') - (t[i] == ')')
            kept.append('-'); i += 1
        else: kept.append(t[i]); i += 1
    kept = [x for x in kept if x not in '()']; sides, side = [], []
    for x in kept + ['|']:
        if x == '|': sides.append(side); side = []
        else: side.append(x)
    return [([x for x in k if x[0] == "'"], [(k[i - 1], k[i + 1]) for i in range(1, len(k) - 1) if k[i] == '<->' and k[i - 1][0] == k[i + 1][0] == "'"]) for k in sides]
quoted = [r for r in rows if '"' in r['query'] and r.get('as_of') and len(re.findall(r'\w+', r['query'])) < 100]; quoted = quoted[:int(opt.get('most', len(quoted)))]
if 'made' in opt:  # searches made from neighbours that stand in the texts here, for a database without the recorded ones
    at = max(r['as_of'] for r in rows if r.get('as_of')); near = sure(f"""with t as materialized (select v.id, v.search from public.search_text_versions v where v.kind = 'comment' and v.started_at <= {lit(at)}::timestamptz and v.ended_at > {lit(at)}::timestamptz order by md5(v.id) limit 60), w as materialized (select t.id, u.lexeme, p.at from t cross join lateral unnest(t.search) u cross join lateral unnest(u.positions) p(at) where u.lexeme ~ '^[a-z]{{4,12}}$')
 select distinct on (a.id) a.lexeme, b.lexeme from w a join w b on b.id = a.id and b.at = a.at + 1 and b.lexeme <> a.lexeme where to_tsquery('english', a.lexeme)::text = quote_literal(a.lexeme) and to_tsquery('english', b.lexeme)::text = quote_literal(b.lexeme) order by a.id, a.at limit {int(opt['made'])}""")
    quoted += [dict(n=f'made{i + 1}', query=q, kinds=k, target='/x?q=x', as_of=at) for i, (a, b) in enumerate(near) for q, k in ((f'"{a} {b}"', 'all'), (f'"{a} {b}" OR "{b} {a}"', 'comment'))]
if len(quoted) < 5: stop(f'only {len(quoted)} searches with a phrase')
print(f'PHRASES: {len(quoted)} recorded searches with quotes, {opt["db"]} | number | kinds | project | words, pairs | brought | stood | asked | pairs | match | specs | of the asked ones by kind: asked/pairs/match')
keep = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); lost = missed = ways = 0; sums = dict.fromkeys(('brought', 'stood', 'asked', 'pairs', 'match', 'specs'), 0)
for r in quoted:
    ask = dict(U.parse_qsl(U.urlsplit(r['target']).query)); project = ask.get('project', ''); kinds = ['comment', 'issue', 'ask', 'message'] if r['kinds'] == 'all' else r['kinds'].split(','); at = r['as_of']; n = r['n']
    tsq = sure(SET + run(r['query'], project, at, 'select tsq::text from q') + 'rollback;')[0][0]; got = split(tsq)
    if got is None or not all(x[0] for x in got) or not any(x[1] for x in got): ways += 1; print(f"PHRASE {n} | {r['kinds']} | today's way: {'not read' if got is None else 'a side without a word' if not all(x[0] for x in got) else 'no two neighbours'}"); keep.write(json.dumps(dict(n=n, way='today')) + '\n'); continue
    AND = lambda turn: ' | '.join('(' + ' & '.join(w + [f'({b} <-> {a})' if turn else f'({a} <-> {b})' for a, b in p]) + ')' for w, p in got); every = ' | '.join('(' + ' & '.join(w) + ')' for w, p in got); need, turned = AND(False), AND(True); words = [x for w, _ in got for x in w]; pairs = [x for _, p in got for x in p]; these = 'array[' + ','.join(map(lit, kinds)) + ']'
    brought = sure(SET + f"select count(*), count(*) filter (where v.kind = 'issue' and v.spec_version is not null and v.ended_at < 'infinity' and v.started_at <= {lit(at)}::timestamptz and v.ended_at > {lit(at)}::timestamptz and v.kind = any({these}) and ({lit(project)} = '' or v.issue_key is null or v.project_key = {lit(project)})) from public.search_text_versions v where v.search @@ {lit(every)}::tsquery;\nrollback;")[0]
    found = sure(SET + run(r['query'], project, at, f"""select x.kind, count(*), count(*) filter (where x.asked), count(*) filter (where x.asked and (x.kind = 'issue' or x.near)), count(*) filter (where x.whole), count(*) filter (where x.whole and x.kind <> 'issue' and not x.near), count(*) filter (where x.whole and x.kind <> 'issue' and not x.turned)
 from (select v.kind, y.asked, case when y.asked then v.match_search @@ {lit(need)}::tsquery end as near, case when y.asked then v.match_search @@ {lit(turned)}::tsquery end as turned, y.asked and v.search @@ q.tsq as whole
       from text_versions v cross join q cross join lateral (select v.kind = any({these}) and ($2 = '' or v.issue_key is null or v.project_key = $2) as asked) y where v.match_search @@ {lit(every)}::tsquery) x group by x.kind order by x.kind""") + 'rollback;')
    t = [sum(int(f[i]) for f in found) for i in range(1, 7)]; one = dict(n=n, kinds=r['kinds'], project=bool(project), words=len(words), near=len(pairs), sides=len(got), bare=sum(not p for _, p in got), brought=int(brought[0]), stood=t[0], asked=t[1], pairs=t[2], match=t[3], specs=int(brought[1]), lost=t[4], turned=t[5], by={f[0]: list(map(int, f[1:5])) for f in found})
    for k in sums: sums[k] += one[k]
    lost += t[4]; missed += t[5]; keep.write(json.dumps(one) + '\n'); keep.flush()
    print(f"PHRASE {n} | {one['kinds']} | {'one' if project else 'none'} | {len(words)}, {len(pairs)}{f', {len(got)} sides' if len(got) > 1 else ''}{', one without a pair' if len(got) > 1 and not all(p for _, p in got) else ''} | " + ' | '.join(f'{one[k]:,}' for k in sums) + ' | ' + ', '.join(f'{f[0]} {f[2]}/{f[3]}/{f[4]}' for f in found if int(f[2])) + (f' | LOST {t[4]}' if t[4] else ''), flush=True)
print(f'IN ALL, {len(quoted) - ways} searches, {ways} more stay with today\'s way | ' + ', '.join(f'{k} {v:,}' for k, v in sums.items())); print(f'LOST ANSWERS with the pairs: {lost} | CONTROL, each pair the other way round: {missed} lost')
if not missed: stop('the control lost no answer')
sys.exit(1 if lost else 0)
