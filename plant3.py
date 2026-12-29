"""plant3.py <dsn> <replay.json> <planted.json> <number of the fixture> <postings.tsv> <deep.tsv>: gives every search production's matches, in one pass.
Each query keeps the shape that production's had: its phrases with their gaps, its AND, OR and NOT, and its number of words. Every word of it is a planted one.
In each branch of its ORs, one item has words that only the row's own texts hold. The index asks for a phrase with AND and leaves a NOT out, so three kinds of texts are planted:
1. in scope and matching: as many standing texts of its kinds and project as the row matched;
2. outside the scope and matching: as many as match production's whole query in any kind, project and version;
4. in the list of the rarest word alone: the index walks that list and looks each entry up under every other word, so two words of each branch stand in as many texts as production's rarest word can, one without the other;
3. reached and not matching: a phrase's first two words the other way round, or the word that a NOT refuses. Only a query that has a phrase or a NOT can have them.
All other words are held by every text. Words go into the index vectors alone, ahead of the text's own, and no text changes. Each text is written once."""
import collections, csv, json, os, re, subprocess, sys, urllib.parse as u
dsn, path, out, F, reach, deep = sys.argv[1:7]; rows = json.load(open(path)); FILL = [f'qf{i:03d}' for i in range(1, 181)]; TAIL = [f'qg{i:02d}' for i in range(1, 25)]
if os.path.exists(out): print('PLANTED before, nothing to do'); sys.exit(0)
def sql(*texts):
    done = subprocess.run(['psql', dsn, '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t'], input='\n;\n'.join(texts) + '\n;\n', capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:500]}')
    return [line.split('\t') for line in done.stdout.splitlines() if line.strip()]
quote = lambda s: "'" + s.replace("'", "''") + "'"; same = {'1001': '140', '1002': '24'}
def read(p): return {l[1]: [int(x) for x in l[6:12]] for l in csv.reader(open(p), delimiter='\t') if l[0] == 'POSTINGS'}
SHARE = float(os.environ.get('REACH_SCALE', 1)); near_ = lambda x: round(x * SHARE) if SHARE != 1 else x  # a small database gets its share of the matches outside a search's scope
far = {k: [near_(x) for x in v] for k, v in read(reach).items()}; L = [l.rstrip('\n').split('\t') for l in open(deep)]; fard = {l[1]: (near_(int(l[3])), near_(int(l[4]))) for l in L if l[0] == 'DOCS'}; shapes = {l[1]: re.sub('LL+', 'L', l[3]) for l in L if l[0] == 'SHAPE'}; shares = {l[1]: l[5] for l in L if l[0] == 'SHAPE'}; TEXTS, LEAST = 1_463_182, min(float(x) for l in L if l[0] == 'SHAPE' for x in l[5].split() if x != '-')
def rarest(shape, share):  # for each branch, the most texts that its rarest word can stand in; a word that is not among the most common stands in at most the smallest known share
    known = sorted((float(x) if x != '-' else LEAST for x in share.split()), reverse=True); sizes = [sum(p.count('L') for p in b.split(' & ') if not p.strip('( ').startswith('!')) for b in shape.split(' | ')]; got, at = [0] * len(sizes), 0
    for i in sorted(range(len(sizes)), key=lambda i: -sizes[i]): part = known[at:at + sizes[i]] or known[-1:]; at += sizes[i]; got[i] = near_(min(part) * TEXTS) if sizes[i] > 1 else 0
    return got
measured = collections.defaultdict(dict)
for l in L:
    if l[0] == 'SCOPED': k = 'document' if l[2] == 'documents_changed_since' else l[2]; measured[l[1]][k] = measured[l[1]].get(k, 0) + near_(int(l[3]))  # every document changed since may have matched then
def built(shape, size, a, b, z):
    """the query's text and, for each branch of its ORs, the words of a text that matches it and of one that the index alone reaches"""
    branches, place, kinds = [], [0], []
    def run(k, gaps):  # k words that every text holds one after the other; a gap needs a place between them
        if len(FILL) - place[0] < k + sum(gaps): place[0] = 0
        words, at = [], place[0]
        for i in range(k): words.append(FILL[at]); at += gaps[i] if i < len(gaps) else 1
        place[0] = at; return words
    for number, branch in enumerate(shape.split(' | ')):
        A, B, Z = (f'{x}{number or ""}' for x in (a, b, z)); items, match, reach_only = [], None, None; parts = [p.strip('() ') for p in branch.split(' & ')]; own = next((i for i, p in enumerate(parts) if '<' in p and not p.startswith('!')), None)
        if own is None: own = next(i for i, p in enumerate(parts) if not p.startswith('!'))
        lone = '<' not in parts[own]; second = next((i for i, p in enumerate(parts) if i != own and not p.startswith('!')), None) if lone else None
        for i, p in enumerate(parts):
            no, p = p.startswith('!'), p.lstrip('!').strip('() '); gaps = [1 if g == '-' else int(g) for g in re.findall(r'<(-|\d+)>', p)]; k = len(gaps) + 1
            if no: words = [Z] + TAIL[:k - 1]; reach_only = reach_only or ('no', Z + ' ' + ' '.join(TAIL[:k - 1]))
            elif i == own and k > 1:
                words = [A, B] + TAIL[:k - 2]; seq = lambda w: ' '.join(x + ' qx' * (g - 1) for x, g in zip(w, gaps + [1])); match = seq(words); reach_only = ('phrase', seq([B, A] + words[2:]))
            elif i == own: words, match = [A], A if second is None else f'{A} qx {B}'
            elif i == second: words = [B] + run(k - 1, gaps[1:]) if k > 1 else [B]
            else: words = run(k, gaps)
            items.append((no, words, gaps))
        if reach_only and reach_only[0] == 'no': reach_only = ('no', match + ' ' + reach_only[1])
        branches.append((items, match, reach_only[1] if reach_only else None, (A, B) if not lone or second is not None else None))
    least = sum(len(b[0]) for b in branches) + len(branches) - 1; spare = size - least; texts = []
    for items, *_ in branches:
        said = []
        for no, words, gaps in items:
            wide = sum(gaps)
            if len(words) == 1: t = words[0]
            elif spare < wide: t = ''.join(w + '_the' * (g - 1) + '_' for w, g in zip(words, gaps + [1]))[:-1]
            else: t = '"' + ' '.join(w + ' the' * (g - 1) for w, g in zip(words, gaps + [1])) + '"'; spare -= wide
            said.append(('-' if no else '') + t)
        texts.append(' '.join(said))
    return ' OR '.join(texts) + ' the' * max(0, spare), [b[1:3] for b in branches], [b[3] for b in branches]
KINDS = ['issue', 'document', 'comment', 'ask', 'message']
groups = collections.defaultdict(list)
for r in rows: n = same.get(r['n'], r['n']); groups[(r['query'], r['project'], r['kinds'], r['by_words'], r['mode'], r['words'], tuple(far[n]), fard[n], shapes[n], n if n in measured else '', shares[n])].append(r)
def scope(r):
    q = u.parse_qs(u.urlsplit(r['target']).query); chosen = KINDS if r['kinds'] == 'all' else r['kinds'].split(','); cut = quote(r['as_of']); of = lambda c: f"and {c} = {quote(q['project'][0])}" if 'project' in q else ''; parts = []
    held = ','.join(quote(k) for k in chosen if k != 'document')
    if held: parts.append(f"""select 'v'::text as source, s.kind, s.id, s.event_seq from public.search_text_versions s where s.kind in ({held}) and s.started_at <= {cut} {of('s.project_key')}
        and not exists (select from public.search_text_versions n where n.kind = s.kind and n.id = s.id and n.event_seq > s.event_seq and n.started_at <= {cut}) and not exists (select from public.search_text_versions_spec p where p.id = s.id and s.kind = 'issue')""")
    if 'document' in chosen: parts.append(f"""select 'd'::text as source, 'document'::text as kind, s.artifact_id::text as id, 0 as event_seq from public.document_search s join public.artifacts a on a.id = s.artifact_id left join public.issues i on i.key = a.issue_key where s.created_at <= {cut} {of('coalesce(i.project_key, a.project_key)')}""")
    return ' union all '.join(parts)
have = dict((k, int(n)) for k, n in sql("select kind, count(*) from public.search_text_versions group by 1", "select 'document', count(*) from public.document_search"))
sql("drop table if exists corpus.adds", "create unlogged table corpus.adds (source text, kind text, id text, event_seq integer, words text, grp integer, what integer)", "create index adds_grp on corpus.adds (grp, source, kind, id, event_seq)"); state, short = {}, []
have_all = sum(have.get(k, 0) for k in ('comment', 'issue', 'ask', 'message')); r0 = lambda g: int(sql(f"select count(*) from corpus.adds where grp = {g} and source = 'v' and what < 4")[0][0])
def split(total, by, room):
    """total texts over the kinds in the shares of by, each kind to what it has, the rest where there is room"""
    whole = sum(by.values()) or 1; got = {k: min(room[k], round(total * by[k] / whole)) for k in by}
    for k in sorted(by, key=lambda k: -(room[k] - got[k])):
        got[k] += min(room[k] - got[k], total - sum(got.values())) if sum(got.values()) < total else 0
    return {k: v for k, v in got.items() if v > 0}
for number, ((query, project, kinds, want, mode, size, f, d, shape, known, share), some) in enumerate(groups.items(), 1):
    reached, whole, *by = f; by = dict(zip(('comment', 'issue', 'ask', 'message'), by)); a, b = f"q{F}a{int(some[0]['n']):04d}", f"q{F}b{int(some[0]['n']):04d}"
    new, branches, pairs = built(shape, size, a, b, f"q{F}z{int(some[0]['n']):04d}"); declared, quota = want, measured[known] if known else {}; want = max(want, sum(quota.values()))
    if len(new) > 1000 or len(new.split()) != size: sys.exit(f"PROVES NOTHING: row {some[0]['n']}, shape {shape}, would have {len(new.split())} words and {len(new)} characters, not {size} words")
    first = min(some, key=lambda r: r['as_of']); cuts = {r['as_of']: r for r in some}.values(); g = int(some[0]['n']); match = [m for m, _ in branches]; wrong = [w for _, w in branches if w]
    pick = lambda words, at='place': f"(array[{','.join(quote(w) for w in words)}])[1 + ({at} % {len(words)})::int]"; order = lambda k, i='id || event_seq': f"hashtextextended({i}, {g * 10 + k})"
    scoped = f"create temp table scoped on commit drop as select distinct * from ({' union all '.join(scope(r) for r in cuts)}) s"
    where = ' or '.join(f"kind = '{k}' and by_kind <= {n}" for k, n in quota.items() if n) or 'true'; rest = f" order by ({where}) desc, place" if quota else ' order by place'
    one = dict((x[1], int(x[2])) for x in sql("begin", f"insert into corpus.adds select source, kind, id, event_seq, {pick(match, 'nth')}, {g}, 1 from (select *, row_number() over ({rest}) as nth from (select s.*, row_number() over (order by {order(1)}) as place, row_number() over (partition by kind order by {order(1)}) as by_kind from ({scope(first)}) s) t) t where nth <= {want}",
        f"select 'ONE', source, count(*) from corpus.adds where grp = {g} group by 2", "commit"))
    two = max(0, whole - one.get('v', 0)); three = max(0, reached - max(whole, one.get('v', 0))) if wrong else 0
    if two + three:
        lines = ["begin", scoped, "analyze scoped", f"create temp table free on commit drop as select v.kind, v.id, v.event_seq, s.id is not null as inside, row_number() over (partition by v.kind, s.id is not null order by {order(2, 'v.id || v.event_seq')}) as place from public.search_text_versions v left join scoped s on s.source = 'v' and s.kind = v.kind and s.id = v.id and s.event_seq = v.event_seq"]
        room2 = dict((x[0], int(x[1])) for x in sql(*lines, "select kind, count(*) from free where not inside group by 1", "commit")); quota2 = split(two, by, {k: room2.get(k, 0) for k in by}); quota3 = split(three, by, {k: max(0, have.get(k, 0) - quota2.get(k, 0) - (one.get('v', 0) if k in kinds or kinds == 'all' else 0)) for k in by})
        within = lambda q, at: ' or '.join(f"(kind = '{k}' and {at} <= {n})" for k, n in q.items()) or 'false'
        sql(*lines, f"create temp table taken on commit drop as select kind, id, event_seq, {pick(match)} as words, 2 as what from free where not inside and ({within(quota2, 'place')})",
            *([f"insert into taken select kind, id, event_seq, {pick(wrong, 'again')}, 3 from (select f.*, row_number() over (partition by f.kind order by f.inside, f.place) as again from free f where not exists (select from taken t where t.kind = f.kind and t.id = f.id and t.event_seq = f.event_seq) and not exists (select from corpus.adds o where o.grp = {g} and o.source = 'v' and o.kind = f.kind and o.id = f.id and o.event_seq = f.event_seq)) x where {within(quota3, 'again')}"] if three else []),
            f"insert into corpus.adds select 'v', kind, id, event_seq, words, {g}, what from taken", "commit")
    walk = [(p, most) for p, most in zip(pairs, rarest(shape, share)) if p and most]
    for number_, ((A, B), most) in enumerate(walk):
        held = int(sql(f"select count(*) from corpus.adds where grp = {g} and source = 'v' and what < 4 and words ~ '\\m{A}\\M'")[0][0]); extra = min(max(0, most - held), (have_all - r0(g)) // 2)
        if extra: sql(f"insert into corpus.adds select 'v', kind, id, event_seq, case when place <= {extra} then '{A}' else '{B}' end, {g}, 4 from (select v.kind, v.id, v.event_seq, row_number() over (order by {order(5 + number_, 'v.id || v.event_seq')}) as place from public.search_text_versions v where not exists (select from corpus.adds o where o.grp = {g} and o.source = 'v' and o.what < 4 and o.kind = v.kind and o.id = v.id and o.event_seq = v.event_seq)) t where place <= {2 * extra}")
    dreached, dwhole = d; outside, off = max(0, dwhole - one.get('d', 0)), max(0, dreached - max(dwhole, one.get('d', 0))) if wrong else 0
    if outside + off:
        sql("begin", scoped, f"insert into corpus.adds select 'd', 'document', id, 0, case when place <= {outside} then {pick(match)} else {pick(wrong or match)} end, {g}, case when place <= {outside} then 2 else 3 end from (select v.artifact_id::text as id, row_number() over (order by {order(3, 'v.artifact_id::text')}) as place from public.document_search v where not exists (select from scoped s where s.source = 'd' and s.id = v.artifact_id::text)) t where place <= {outside + off}", "commit")
    done = collections.Counter({(x[0], x[1]): int(x[2]) for x in sql(f"select source, what, count(*) from corpus.adds where grp = {g} group by 1, 2")}); w, r_ = done['v', '1'] + done['v', '2'], sum(done['v', k] for k in '123'); dw, dr = done['d', '1'] + done['d', '2'], sum(done['d', k] for k in '123'); found = one.get('v', 0) + one.get('d', 0)
    if found < want or w < whole or r_ < reached or dw < dwhole or dr < dreached: short.append(some[0]['n'])
    for r in some: state[r['n']] = dict(query=new, found=found, word=a)
    print(f"PLANT3 rows {','.join(r['n'] for r in some)}, {mode} {project} {kinds}, {size} words, shape {shape[:60]}: in scope {found} of {want}{f' (measured, declared {declared})' if known else ''}; matching anywhere {w} of {whole}; reached {r_} of {reached}; documents matching {dw} of {dwhole}, reached {dr} of {dreached}; the rarest word's list {[most for _, most in walk] or 'as reached'}, planted alone {done['v', '4']}", flush=True)
index = [i[0] for i in sql("select indexdef from pg_indexes where schemaname = 'public' and indexdef ilike '%using gin%' and tablename in ('search_text_versions', 'document_search')")]; names = [i.split()[2] for i in index]; fill = quote(' '.join(FILL) + ' qx')
sql("create index on corpus.adds (source, kind, id, event_seq)", "analyze corpus.adds", *[f'drop index public.{n}' for n in names], "set session_replication_role = replica",
    f"update public.search_text_versions v set search = to_tsvector('simple', {fill} || coalesce(' ' || (select string_agg(a.words, ' qx ' order by a.grp) from corpus.adds a where a.source = 'v' and a.kind = v.kind and a.id = v.id and a.event_seq = v.event_seq), '')) || v.search",
    f"update public.document_search d set search = to_tsvector('simple', {fill} || coalesce(' ' || (select string_agg(a.words, ' qx ' order by a.grp) from corpus.adds a where a.source = 'd' and a.id = d.artifact_id::text), '')) || d.search", *index, "vacuum analyze public.search_text_versions", "vacuum analyze public.document_search")
json.dump(state, open(out, 'w')); print(f"PLANTED {len(groups)} searches in one pass, {sum(int(x[0]) for x in sql('select count(*) from corpus.adds'))} words' places; short for want of texts: rows {short or 'none'}")
