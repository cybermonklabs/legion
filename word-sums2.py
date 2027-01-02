"""word-sums.py <list> <folder> db= [table=z_places.words_filled] [docs=z_places.documents]: for each recorded past-time search of the list that can find documents, the sum over its words of the documents that hold the word, counted exactly in the rows of words. The function of the new form reads all these rows, so its time follows this sum. Beside it the ten commonest words of the copy, of any kind, as shares; a search is named by its number, no word is printed.
FOUR gives beside it, for each search by itself: rare, the documents of the rarest word that every hit must hold (for an OR the sum over its sides); hits, the documents that match the whole question; words, how many different words; and the first two times the words. hits_x is the least that any form over these rows must read.
The documents and their rows are both read from the filled pair of tables, which a trial of the log has changed since; words that a trial made (zqk...) are left out.
The same numbers are taken from production by a closed read. Reading of the architect, fixed before the numbers: if production's sums at 95 and 99 of 100 are at most 10 % above those of the 60 searches of less than a day here, the verdict of x3cabf stands; if they are higher, it holds only for the copy's words."""
import collections, datetime, json, os, re, statistics as S, subprocess, sys, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
TABLE, DOCS = opt.get('table', 'z_places.words_filled'), opt.get('docs', 'z_places.documents_filled'); lit = lambda v: "'" + v.replace("'", "''") + "'"
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\x1f'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:300], flush=True); sys.exit(2)
    return [l.split('\x1f') for l in g.stdout.split('\n') if l]
src = open(os.path.join(HERE, 'one-word-statement.sql')).read(); i = src.index('select websearch_to_tsquery('); EXPR = src[i + len('select '):src.index(' as tsq,', i)]
rows = json.load(open(sys.argv[1])); rows = rows if isinstance(rows, list) else list(rows.values())[0]; want = [r for r in rows if r.get('kinds', 'all') == 'all' or 'document' in r['kinds']]; chosen = {}
for r in want: chosen.setdefault((r['query'], r['target'], r['as_of']), r)
texts = list(dict.fromkeys(r['query'] for r in want)); lex = collections.defaultdict(set); ors = {}
for n, w, o in psql(''.join(f"select {k}, m[1], regexp_replace(t::text, '''(?:[^'']|'''')*''', '', 'g') ~ '[|]' from (select {EXPR.replace('$1', lit(x))} as t) x, regexp_matches(querytree(t), '''((?:[^'']|'''')*)''', 'g') m;\n" for k, x in enumerate(texts))): lex[texts[int(n)]].add(w.replace("''", "'")); ors[texts[int(n)]] = o == 't'
sides = collections.defaultdict(lambda: collections.defaultdict(set))
for n, side, w in psql(''.join(f"select {k}, side, substr(tok, 2, length(tok) - 2) from (select m[1] as tok, count(*) filter (where m[1] = '|') over (order by ord) as side from (select {EXPR.replace('$1', lit(x))} as t) x, regexp_matches(querytree(t), '(''(?:[^'']|'''')*''|[|])', 'g') with ordinality r(m, ord)) y where tok <> '|';\n" for k, x in enumerate(texts))): sides[texts[int(n)]][int(side)].add(w.replace("''", "'"))
assert all(set().union(*sides[x].values()) == lex[x] for x in lex), 'the sides hold other words than the search'
every = sorted({w for v in lex.values() for w in v}); t = time.time(); have = {w: int(c) for w, c in psql(f"select word, count(*) from {TABLE} where word = any (array[{', '.join(map(lit, every))}]::text[]) group by word;")}; total = int(psql(f'select count(*) from {DOCS}')[0][0])
print(f"{len(want)} searches of the list can find documents, {len(chosen)} different, {len(texts)} texts, {len(every)} words, {len(every) - len(have)} of them in no document | counted in {time.time() - t:.0f} s over {total} documents", flush=True)
t = time.time(); asked = [x for x in texts if lex[x]]; hits = {texts[int(n)]: int(c) for n, c in psql('set max_parallel_workers_per_gather = 8;\n' + ''.join(f"select {texts.index(x)}, count(*) from {opt.get('match', DOCS)} where search @@ {EXPR.replace('$1', lit(x))};\n" for x in asked))}; print(f"the documents that match each whole question, counted in {time.time() - t:.0f} s for {len(asked)} texts", flush=True)
t = time.time(); top = [(w, int(c)) for w, c in psql(f"set max_parallel_workers_per_gather = 8; select word, count(*) from {TABLE} where word < 'zqk' or word >= 'zql' group by word order by 2 desc, 1 limit {int(opt.get('top', 40))};")]; ten = {w for w, _ in top[:10]}
kind = lambda w: 'letters' if re.fullmatch('[a-z]{3,}', w) else 'short' if re.fullmatch('[a-z]{1,2}', w) else 'digits' if re.fullmatch('[0-9.-]+', w) else 'mixed'
print(f"THE COMMONEST WORDS of any kind, in {time.time() - t:.0f} s: " + ' '.join(f"{c}={c / total:.3f}({kind(w)})" for w, c in top), flush=True)
at = lambda v, q: sorted(v)[max(0, -(-int(len(v) * q * 1000) // 1000) - 1)]; when = lambda t: datetime.datetime.fromisoformat(t.replace('Z', '+00:00')); MOMENT = when(opt.get('moment', '2026-11-24T13:41:25.812227Z')); young = lambda r: (MOMENT - when(r['as_of'])).total_seconds() < 86400
def told(name, some):
    known = [r for r in some if lex[r['query']]]; v = [sum(have.get(w, 0) for w in lex[r['query']]) for r in known]; c = [r for r in known if lex[r['query']] & ten]; rare = [r for r in c if not ors[r['query']] and any(have.get(w, 0) < .01 * total for w in lex[r['query']])]
    if not v: print(f'SUMS {name}: none'); return
    for r, s in zip(known, v): out.write(json.dumps(dict(group=name, n=r['n'], sum=s, words=len(lex[r['query']]), most=max(have.get(w, 0) for w in lex[r['query']]))) + '\n')
    print(f"SUMS {name}: {len(some)} searches, {len(some) - len(known)} without a word to ask for | documents over all words: middle {at(v, .5)}, 95 of 100 {at(v, .95)}, 99 of 100 {at(v, .99)}, largest {max(v)} | with one of the ten commonest words {len(c)}, of these joined by AND with a rare one {len(rare)}", flush=True)
def four(name, some):
    each = []
    for r in some:
        x = r['query']
        if not lex[x]: continue
        rare = sum(min(have.get(w, 0) for w in v) for v in sides[x].values()); n = len(lex[x]); each.append(dict(group=name, n=r['n'], four=dict(sum=sum(have.get(w, 0) for w in lex[x]), rare=rare, hits=hits[x], words=n, rare_x=rare * n, hits_x=hits[x] * n)))
        out.write(json.dumps(each[-1]) + '\n'); assert hits[x] <= rare, f"search {r['n']} has more matches than its rarest words allow"
    if each: print(f"FOUR {name}, {len(each)} searches, middle/95/99/largest | " + ' | '.join(f"{k} {at(v, .5)}/{at(v, .95)}/{at(v, .99)}/{max(v)}" for k in each[0]['four'] for v in [[e['four'][k] for e in each]]), flush=True)
recorded, different = want, list(chosen.values())
for name, some in (('recorded, less than a day, different (the 60 of x3cabf)', [r for r in different if young(r)]), ('recorded, a day or more, different (the 30)', [r for r in different if not young(r)]), ('recorded, less than a day, with repeats', [r for r in recorded if young(r)]), ('recorded, a day or more, with repeats', [r for r in recorded if not young(r)])): told(name, some); four(name, some)
