"""plant4.py plant|pad|fill <dsn> <replay.json> <planted.json> <number of the fixture> <directory of postings.tsv, deep.tsv and alias.tsv>
Gives each captured search the work that production's keyword index and table give it. Every query keeps production's shape: each word with its own number, so a repeated word stays one word, its phrases with their gaps, AND, OR, NOT, and its number of words.

plant, on the texts that the past times can read:
1. in scope and matching: as many standing texts of the row's kinds and project as it matched;
2. outside the scope and matching the whole query; 3. reached by the index and refused by the query: as many of each kind of item as production's index reaches. Only a phrase or a NOT can refuse; the refused texts hold the phrase out of order, or the word that the NOT names. They are taken first from texts that the row's kinds, past time and scope let through, so that the server does read them and test the whole query.
A row over every project takes its documents first among its matches in scope: production's stand there.
fill, last of all, adds documents up to production's number by documents.sql. A row's documents that the database cannot supply are owed to it: as matches where the row searches another project, else as refused ones alone, so none of them is a match in a scope.
Never planted: an issue with a vector of its own in search_text_versions_spec, and what was deleted. A kind with too few texts ends the run, unless ALLOW_SHORT is set.
pad, inserts alone: later versions of existing comments, after every past time that a row reads, until the table has production's number of rows.
4. each word of a query that is rare in production, and the two rarest of each branch of an OR, stand in as many texts as in production. Of those two a padding text holds only one, so it matches nothing.
Every other word stands in every text, so in more than in production.
All of it is in the index vectors, ahead of the text's own words. No body, item or meaning vector changes. REACH_SCALE gives a small database its share."""
import time, collections, csv, json, os, re, subprocess, sys, urllib.parse as u
phase, dsn, path, out, F, K = sys.argv[1:7]; SHARE = float(os.environ.get('REACH_SCALE', 1)); part = lambda x: round(x * SHARE) if SHARE != 1 else x; ROWS, FILLERS = 1_463_182, 80
os.environ['PGOPTIONS'] = (os.environ.get('PGOPTIONS', '') + ' -c temp_file_limit=60GB').strip()
def sql(*texts, tries=3):
    done = subprocess.run(['psql', dsn, '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t'], input='\n;\n'.join(texts) + '\n;\n', capture_output=True, text=True)
    if done.returncode and tries and done.stderr.startswith('psql: error: connection to server'): time.sleep(1); return sql(*texts, tries=tries - 1)  # refused before any statement ran
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:500]}')
    return [line.split('\t') for line in done.stdout.splitlines() if line.strip()]
quote = lambda s: "'" + s.replace("'", "''") + "'"; tsv = lambda name: [l.rstrip('\n').split('\t') for l in open(f'{K}/{name}')]; KINDS = ['issue', 'document', 'comment', 'ask', 'message']
far = {l[1]: tuple(part(int(x)) for x in l[6:12]) for l in tsv('postings.tsv') if l[0] == 'POSTINGS'}; deep, alias = tsv('deep.tsv'), tsv('alias.tsv'); docs = {l[1]: (part(int(l[3])), part(int(l[4]))) for l in deep if l[0] == 'DOCS'}
measured, words, shape = collections.defaultdict(dict), collections.defaultdict(dict), {l[1]: l[4] for l in alias if l[0] == 'NSHAPE'}
for l in deep:
    if l[0] == 'SCOPED': k = 'document' if l[2] == 'documents_changed_since' else l[2]; measured[l[1]][k] = measured[l[1]].get(k, 0) + part(int(l[3]))  # a document changed since may have matched then
for l in alias:
    if l[0] == 'WORD': words[l[1]][int(l[2])] = (part(int(l[3])), l[4] == 'counted')
rows = json.load(open(path)); same = {'1001': '140', '1002': '24'}; groups = collections.defaultdict(list)
for r in rows: n = same.get(r['n'], r['n']); groups[(r['query'], r['project'], r['kinds'], r['by_words'], r['mode'], r['words'], far[n], docs[n] if r['kinds'] == 'all' or 'document' in r['kinds'].split(',') else (0, 0), shape[n], tuple(sorted(words[n].items())), n if n in measured and r['n'] not in same else '')].append(r)  # a supplementary row has its own kinds, so its own declared count
names = iter(range(1, 1000)); lexeme = lambda: f'q{F}{next(names):03d}'; FILL = [lexeme() for _ in range(FILLERS)]; reserved, APART = [], ' qx' * 7 + ' '
shares = {(l[0], l[1]): tuple(int(x) for x in l[2:6]) for l in tsv('shares.tsv')[1:]}  # production, for each search and kind: reached, standing, replaced before the past time; then what the earlier database reached, at least as many as which each search reaches here
ADDED, REVISED = part(50_000), part(15_000)
class Search:
    """one query: its text, and for each branch what a text holds that matches it and one that the index reaches and the query refuses"""
    def __init__(s, text, count, size, reached, whole):
        s.lex, common = {}, iter(FILL); parsed = []
        for branch in text.split(' | '):
            items = []
            for p in branch.split(' & '):
                p = p.strip('( )'); no = p.startswith('!'); p = p.lstrip('!').strip('( )'); items.append((no, [int(x) for x in re.findall(r'W(\d+)', p)], [1 if g == '-' else int(g) for g in re.findall(r'<(-|\d+)>', p)]))
            parsed.append(items)
        s.own = {}
        for items in parsed:
            held = sorted({w for no, ws, _ in items if not no for w in ws}, key=lambda w: count[w][0])
            for w in held[:2] + [w for w in held if count[w][1]] + [w for no, ws, _ in items if no for w in ws]: s.own.setdefault(w, count[w][0])
        for w in s.own: s.lex[w] = lexeme()
        s.branches = []
        for items in parsed:
            held = sorted({w for no, ws, _ in items if not no for w in ws}, key=lambda w: count[w][0]); no = next((i for i, x in enumerate(items) if x[0]), None); phrase = next((i for i, x in enumerate(items) if not x[0] and len(set(x[1])) > 1 and any(w in s.own for w in x[1])), None)
            if no is None and phrase is None:
                phrase = next((i for i, x in enumerate(items) if not x[0] and len(set(x[1])) > 1), None)
                if phrase is not None and items[phrase][1][0] not in s.lex: s.lex[items[phrase][1][0]] = lexeme(); reserved.append(s.lex[items[phrase][1][0]])  # stands in every text, in no other query
            for w in held:
                if w not in s.lex: s.lex[w] = next(common)
            say = lambda x: ' '.join(s.lex[w] + ' qx' * (g - 1) for w, g in zip(x[1], x[2] + [1])); right = [say(x) for x in items if not x[0]]
            wrong = APART.join(right + [say(items[no])]) if no is not None else APART.join(say(x) if i != phrase else APART.join(s.lex[w] for w in reversed(x[1])) for i, x in enumerate(items) if not x[0]) if phrase is not None else None
            s.branches.append(dict(held=held, right=APART.join(right), wrong=wrong, most=count[held[0]][0]))
        least = sum(map(len, parsed)) + len(parsed) - 1; spare = size - least; texts = []
        for items in parsed:
            said = []
            for no, ws, gaps in items:
                wide = sum(gaps)
                if len(ws) == 1: t = s.lex[ws[0]]
                elif spare < wide: t = ''.join(s.lex[w] + '_the' * (g - 1) + '_' for w, g in zip(ws, gaps + [1]))[:-1]
                else: t = '"' + ' '.join(s.lex[w] + ' the' * (g - 1) for w, g in zip(ws, gaps + [1])) + '"'; spare -= wide
                said.append(('-' if no else '') + t)
            texts.append(' '.join(said))
        s.text = ' OR '.join(texts) + ' the' * max(0, spare)
    def places(s, reached, whole):
        """which of the reached texts, numbered from 1 with the matching ones first, hold which branch: (first, how many, right, wrong). A branch of one word cannot refuse."""
        got, at, left = [], 0, reached; one = [b for b in s.branches if not b['wrong']]; more = [b for b in s.branches if b['wrong']]
        for b in one: n = min(b['most'], whole) if whole else 0; got.append((at % max(whole, 1), n, b)); at += n
        at = min(at, whole); total = sum(b['most'] for b in more) or 1; need = reached - at if more else 0; start = at
        for i, b in enumerate(more): n = min(reached, max(1, min(b['most'], -(-need * b['most'] // total)))) if need > 0 else 0; got.append((start % max(reached, 1), n, b)); start += n
        if more and need > 0 and start < reached: first, n, b = got[-1]; got[-1] = (first, n + reached - start, b)
        if not more and at < whole and one: first, n, b = got[-1]; got[-1] = (first, n + whole - at, b)
        return [g for g in got if g[1] > 0]
USABLE = """not (v.kind = 'issue' and exists (select from public.search_text_versions_spec p where p.id = v.id)) and not (v.kind = 'comment' and exists (select from public.comments x where x.id = v.id::uuid and x.deleted_at is not null)) and not (v.kind = 'message' and exists (select from public.messages x where x.id = v.id::uuid and x.deleted_at is not null))"""; LIVE = "a.kind = 'doc' and not exists (select from public.artifact_deletions x where x.artifact_id = a.id and x.deleted_at is not null)"
def scope(r):
    q = u.parse_qs(u.urlsplit(r['target']).query); chosen = KINDS if r['kinds'] == 'all' else r['kinds'].split(','); cut = quote(r['as_of']); of = lambda c: f"and {c} = {quote(q['project'][0])}" if 'project' in q else ''; parts = []; held = ','.join(quote(k) for k in chosen if k != 'document')
    if held: parts.append(f"""select 'v'::text as source, s.kind, s.id, s.event_seq from public.search_text_versions s where s.kind in ({held}) and s.started_at <= {cut} {of('s.project_key')}
        and not exists (select from public.search_text_versions n where n.kind = s.kind and n.id = s.id and n.event_seq > s.event_seq and n.started_at <= {cut}) and {USABLE.replace('v.', 's.')}""")
    if 'document' in chosen: parts.append(f"""select 'd'::text as source, 'document'::text as kind, s.artifact_id::text as id, 0 as event_seq from public.document_search s join public.artifacts a on a.id = s.artifact_id left join public.issues i on i.key = a.issue_key where {LIVE} and s.created_at <= {cut} {of('coalesce(i.project_key, a.project_key)')}""")
    return ' union all '.join(parts)
searches = {key: Search(key[8], dict(key[9]), key[5], *key[6][:2]) for key in groups}
for key, some in groups.items():
    t = searches[key].text
    if len(t) > 1000 or len(t.split()) != key[5]: sys.exit(f"PROVES NOTHING: row {some[0]['n']} would have {len(t.split())} words and {len(t)} characters, not {key[5]} words")
BASE = APART.join(FILL + reserved) + APART; gin = "select indexdef from pg_indexes where schemaname = 'public' and indexdef ilike '%using gin%' and tablename in ('search_text_versions', 'document_search')"
def held(spans, extra):
    """How many of the added texts these spans cover, each text once: a span goes round at the end."""
    cut, total, end = [], 0, 0
    for first, n, _ in spans: cut += [(first, min(first + n, extra))] + ([(0, first + n - extra)] if first + n > extra else [])
    for first, last in sorted(cut): total += max(0, last - max(first, end)); end = max(end, last)
    return total
def spread(g, o, extra):
    """The added texts of one row, as (first, how many, words): those of its branches, then each word's own, up to the number of texts that hold it in production."""
    at, got, whole = g * 7919 % extra, [], o['whole']  # the texts of a branch hold its words and no other's
    for i, (b, w) in enumerate(zip(o['words'], o['refused'])):
        n = o['reached'] // len(o['words']) + (i < o['reached'] % len(o['words'])); good = min(n, whole); whole -= good
        for m, t in ((good, b), (n - good, w)):
            if m > 0: got.append((at % extra, min(m, extra), t)); at += m
    pair = {x for p in o['pairs'] for x in p}
    for x in sorted(o['lists'], key=lambda x: x not in pair):
        want = min(extra, o['lists'][x][0] - o['lists'][x][1]); has = [t for t in got if x in t[2].split()]; n = max(0, want - held(has, extra))
        while n and (lack := want - held(has + [(at % extra, min(n, extra), x)], extra)) > 0: n += lack  # its own texts can be some that a branch gave it already
        if n > 0: got.append((at % extra, min(n, extra), x)); at += n
    return got
if phase == 'comments':
    if sql("select to_regclass('corpus.added') is not null")[0][0] == 't': print('COMMENTS added before, nothing to do'); sys.exit(0)
    def opened():
        """what the measured reads that are no searches open, and the issues of it"""
        done = subprocess.run([sys.executable, f'{K}/matrix.py', dsn, '--facts'], capture_output=True, text=True); lines = [l for l in done.stdout.splitlines() if l.startswith('/api/')]
        if len(lines) < 20: sys.exit(f'PROVES NOTHING: the reads of the matrix are not named: {done.stdout[-300:]} {done.stderr[-300:]}')
        ids = sorted(set(re.findall(r'/(?:comments|asks|artifacts)/([0-9a-f]{8}-[0-9a-f-]{27})', ' '.join(lines)))); keys = set(re.findall(r'/issues/([A-Za-z0-9_-]+)', ' '.join(lines)))
        if ids: keys |= {x[0] for t in ('comments', 'asks', 'artifacts') for x in sql(f"select issue_key from public.{t} where issue_key is not null and id in ({','.join(quote(i) for i in ids)})")}
        return lines, sorted(keys)
    before, keys = opened(); first, newest = sql("select min(created_at), max(created_at) from public.events")[0]
    earliest = min(r['as_of'] for r in rows if sql(f"select {quote(r['as_of'])}::timestamptz > {quote(first)}::timestamptz")[0][0] == 't'); top = f"{quote(earliest)}::timestamptz - interval '1 second'"; pick = lambda what, salt: f"(abs(hashtextextended({what}, {salt})) % 1000000) / 1000000.0"
    fixtures = "select issue_key from public.comments where issue_key is not null and created_at <= " + f"{quote(earliest)}::timestamptz group by 1 order by count(*) desc, 1 limit 1"
    said = sql("begin", "set local session_replication_role = replica", "create table corpus.added (id uuid primary key, revised boolean not null)",
        f"create temp table largest on commit drop as select greatest(count(*), {0 if SHARE == 1 else 40}) as n from public.comments where created_at <= {quote(earliest)}::timestamptz and issue_key = ({fixtures})",
        f"create temp table homes on commit drop as select i.key, i.project_key, i.created_at, (select count(*) from public.comments c where c.issue_key = i.key) as has from public.issues i where i.created_at < {quote(earliest)}::timestamptz - interval '1 hour' and i.key <> all (array[{','.join(quote(k) for k in keys)}]::text[]) and i.key not in ({fixtures}) and not exists (select from public.comment_deliveries d join public.comments c on c.id = d.comment_id where c.issue_key = i.key)",
        f"create temp table posts on commit drop as select row_number() over (order by j, hashtextextended(key, 7)) as n, key, project_key, greatest(created_at, {quote(first)}::timestamptz) as low from homes, largest, generate_series(1, least(greatest(0, largest.n - has), 4 + 4 * {ADDED} / (select count(*) from homes))) j order by 1 limit {ADDED}",
        f"create temp table texts on commit drop as select row_number() over (order by hashtextextended(v.id, 8)) as n, count(*) over () as many, v.*, to_jsonb(c) as post from (select distinct on (id) * from public.search_text_versions where kind = 'comment' order by id, event_seq desc) v join public.comments c on c.id = v.id::uuid where c.deleted_at is null and c.ask_id is null and c.artifact_id is null and c.reply_to is null and c.answers is null and c.anchor is null and c.issue_key is not null",
        f"create temp table made on commit drop as select p.*, md5('added comment ' || p.n)::uuid as id, p.n <= {REVISED} as revised, low + ({top} - low) * {pick("'begun' || p.n", 9)} as begun from posts p", "alter table made add column changed timestamptz, add column own bigint, add column older bigint", "update made set own = 1 + (n - 1) % many, older = 1 + (n - 1 + many / 2) % many from (select max(many) as many from texts) t", "create unique index on texts (n)", "analyze texts",
        f"update made set changed = begun + ({top} - begun) * (0.02 + 0.96 * {pick("'changed' || n", 10)}) where revised",
        "analyze made", "insert into corpus.added select id, revised from made",
        "insert into public.comments select (jsonb_populate_record(null::public.comments, t.post || jsonb_build_object('id', m.id, 'issue_key', m.key, 'project_key', case when t.post ->> 'project_key' is null then null else m.project_key end, 'created_at', m.begun, 'edited_at', m.changed))).* from made m join texts t on t.n = m.own",
        """create temp table stamped on commit drop as with at as (select m.id::text as id, 1 as version, m.key, m.project_key, m.begun as at, m.n from made m union all select m.id::text, 2, m.key, m.project_key, m.changed, m.n from made m where revised),
            held as (select id, version, key, project_key, at, n, null::bigint as event from at union all select null, null, null, null, created_at, null, e.id from public.events e) select * from (select *, max(event) over (order by at, event nulls last) as last from held) h where id is not null""",
        """insert into public.search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
            select t.kind, s.id, s.key, s.project_key, coalesce(s.last, 1), (select coalesce(max(e.seq), 0) from public.events e where e.issue_key = s.key and e.created_at <= s.at) + s.version, s.at, t.body, t.body_from, t.spec_artifact_id, t.spec_version, t.search
            from stamped s join made m on m.id = s.id::uuid join texts t on t.n = case when m.revised and s.version = 1 then m.older else m.own end""",
        f"select 'ADDED', (select count(*) from made), (select count(*) from made where revised), (select count(distinct key) from made), (select max(has + (select count(*) from made m where m.key = h.key)) from homes h where h.key in (select key from made)), (select n from largest), (select min(begun) from made), (select min(changed) from made), (select max(greatest(begun, changed)) from made), (select count(*) from made m where revised and not (begun < changed and changed < {quote(earliest)}::timestamptz))",
        "commit", "vacuum analyze public.comments", "vacuum analyze public.search_text_versions"); got = next(x for x in said if x[0] == 'ADDED'); after, _ = opened()
    print(f"COMMENTS {got[1]} of {ADDED} added, {got[2]} of {REVISED} with an older version, on {got[3]} issues, none with more than {got[4]} comments, where the largest fixture has {got[5]}; begun from {got[6]}, replaced from {got[7]}, all by {got[8]}; the history begins {first}, the earliest past time inside it is {earliest}")
    if after != before: sys.exit(f"PROVES NOTHING: the added comments change what the measured reads open: {[(a[:200], b[:200]) for a, b in zip(before, after) if a != b][:3]}")
    if int(got[1]) != ADDED or int(got[2]) != REVISED or int(got[4]) > int(got[5]) or int(got[9]): sys.exit('PROVES NOTHING: the added comments are not what the check says')
    print(f'COMMENTS the {len(before)} reads of the matrix open what they opened before, {len(keys)} issues, none of which got a comment'); sys.exit(0)
if phase == 'fill':
    have, given = int(sql("select count(*) from public.document_search")[0][0]), json.load(open(out + '.owed')); extra = part(158_715) - have; index = [i[0] for i in sql(gin) if 'document_search' in i[0]]; spans = []
    if extra <= 0: print(f'DOCUMENTS {have}, nothing to add'); sys.exit(0)
    for g, o in given.items():
        at = int(g) * 7919 % extra
        for n, texts in ((o['papers']['right'], o['words']), (o['papers']['wrong'], o['refused'])):
            if n > extra: sys.exit(f'PROVES NOTHING: row {g} is owed {n} documents of {extra}')
            for i, t in enumerate(texts):
                m = n // len(texts) + (i < n % len(texts))
                if m > 0: spans.append((at % extra, m, BASE + t + APART)); at += m
    sql("drop table if exists corpus.papers", "create unlogged table corpus.papers (first integer, many integer, words text)", *[f"insert into corpus.papers values {', '.join(f'({a}, {n}, {quote(t)})' for a, n, t in spans[i:i + 400])}" for i in range(0, len(spans), 400)])
    text = open(f'{K}/documents.sql').read()
    for name, value in dict(extra=str(extra), drop=' '.join(f'drop index public.{i.split()[2]};' for i in index), create='; '.join(index)).items(): text = text.replace('{' + name + '}', value)
    for line in sql(text): print('DOCUMENTS', *line)
    print(f"DOCUMENTS owed to rows and given: {sum(n for _, n, _ in spans)} places in {len(spans)} spans"); sys.exit(0)
if phase == 'plant':
    if os.path.exists(out): print('PLANTED before, nothing to do'); sys.exit(0)
    have = {k: int(n) for k, n in sql("select kind, count(*) from public.search_text_versions group by 1")}; sql("drop table if exists corpus.adds, corpus.branches", "create unlogged table corpus.adds (grp integer, source text, kind text, id text, event_seq integer, what integer, place integer)", "create unlogged table corpus.branches (grp integer, source text, first integer, many integer, reached integer, whole integer, words text, refused text)", "drop table if exists corpus.stood",
        f"create unlogged table corpus.stood as select v.kind, v.id, v.event_seq, v.started_at, min(v.started_at) over (partition by v.kind, v.id order by v.event_seq rows between 1 following and unbounded following) as ended_at, ({USABLE}) as usable from public.search_text_versions v", "create index on corpus.stood (kind, id, event_seq)", "analyze corpus.stood"); asked, chosen = {}, collections.Counter(); state, owed, short = {}, {}, []
    for key, some in groups.items():
        query, project, kinds, want, mode, size, f, d, text, count, known = key; s = searches[key]; g = int(some[0]['n']); reached, whole, *by = f; by = dict(zip(('comment', 'issue', 'ask', 'message'), by)); quota = measured[known] if known else {'document': min(d[1], want)} if project == 'none' else {}; inside = lambda k: kinds == 'all' or k in kinds.split(',')
        if project == 'none' and not any(b['wrong'] for b in s.branches):  # every standing text that such a search matches is in its scope, so at least as many of each kind as must stand get a place there
            had_ = {k: shares[same.get(some[0]['n'], some[0]['n']), k] for k in by}; goal_ = {k: max(by[k], part(had_[k][3])) for k in by}; goal_['comment'] += max(0, max(reached, whole) - sum(goal_.values()))
            quota = dict(quota, **{k: max(quota.get(k, 0), -(-had_[k][1] * goal_[k] // had_[k][0])) for k in by if inside(k) and had_[k][0]})
            if inside('message') and goal_['message']:  # the database holds no replaced message, so what is not later than the past time stands
                late = int(sql(f"select count(*) from corpus.stood where kind = 'message' and usable and started_at > {quote(min(r['as_of'] for r in some))}")[0][0]); quota['message'] = max(quota.get('message', 0), goal_['message'] - late)
        declared, want = want, max(want, sum(quota.values()))
        first = min(some, key=lambda r: r['as_of']); cuts = {r['as_of']: r for r in some}.values(); order = lambda k, i="id || event_seq": f"hashtextextended({i}, {g * 10 + k})"; last = max(r['as_of'] for r in some)
        where = ' or '.join(f"kind = '{k}' and by_kind <= {n}" for k, n in quota.items() if n) or 'true'
        one = {x[1]: int(x[2]) for x in sql("begin", f"insert into corpus.adds select {g}, source, kind, id, event_seq, 1, row_number() over (partition by source order by nth) from (select *, row_number() over (order by ({where}) desc, place) as nth from (select s.*, row_number() over (order by {order(1)}) as place, row_number() over (partition by kind order by {order(1)}) as by_kind from ({scope(first)}) s where s.kind <> 'comment' or s.id not in (select id::text from corpus.added)) t) t where nth <= {want}", f"select 'ONE', source, count(*) from corpus.adds where grp = {g} group by 2", "commit")}
        v1, d1 = one.get('v', 0), one.get('d', 0); whole, dwhole = max(whole, v1), max(d[1], d1); reached, dreached = max(reached, whole), max(d[0], dwhole); refuses = any(b['wrong'] for b in s.branches)
        if not refuses: whole, dwhole = reached, dreached
        mine = collections.Counter({x[0]: int(x[1]) for x in sql(f"select kind, count(*) from corpus.adds where grp = {g} and source = 'v' group by 1")}); source_row = same.get(first['n'], first['n']); had = {k: shares[source_row, k] for k in by}; goal = {k: max(by[k], mine[k], part(had[k][3])) for k in by}
        if sum(goal.values()) < reached: goal['comment'] += reached - sum(goal.values())
        reached = sum(goal.values()); whole = whole if refuses else reached  # a declared load above production's in one kind takes nothing from another
        match = {k: min(goal[k] - mine[k], round(max(0, whole - v1) * goal[k] / (sum(goal.values()) or 1))) for k in by}  # production's matching texts were not counted by kind, so they take the reached ones' shares
        for k in sorted(by, key=lambda k: -goal[k]): match[k] += min(goal[k] - mine[k] - match[k], max(0, whole - v1 - sum(match.values())))
        refuse = {k: goal[k] - mine[k] - match[k] for k in by} if refuses else {k: 0 for k in by}; pads = dict(right=0, wrong=0); lack = {}
        if sum(match.values()) + sum(refuse.values()) or dreached > d1:
            cut = quote(first['as_of'])
            held_ = sql("drop table if exists corpus.scoped, corpus.free", f"create unlogged table corpus.scoped as select distinct * from ({' union all '.join(scope(r) for r in cuts)}) s", "create index on corpus.scoped (source, kind, id, event_seq)", "analyze corpus.scoped",
                f"create unlogged table corpus.free as select v.kind, v.id, v.event_seq, s.id is not null as inside, case when v.started_at > {cut} then 'later' when v.ended_at <= {cut} then 'replaced' else 'standing' end as class, {order(2, 'v.id || v.event_seq')} as h from corpus.stood v left join corpus.scoped s on s.source = 'v' and s.kind = v.kind and s.id = v.id and s.event_seq = v.event_seq where v.usable and not exists (select from corpus.adds a where a.grp = {g} and a.source = 'v' and a.kind = v.kind and a.id = v.id and a.event_seq = v.event_seq)", "analyze corpus.free",
                "select kind, class, count(*) filter (where not inside), count(*) from corpus.free group by 1, 2"); outer, every = collections.Counter({(x[0], x[1]): int(x[2]) for x in held_}), collections.Counter({(x[0], x[1]): int(x[3]) for x in held_}); right, wrong = collections.Counter(), collections.Counter()
            for k in by:
                todo = match[k] + refuse[k]; base, stands, ended, _ = had[k]
                if not base: stands, ended, base = 0, 0, 1  # production's search reached none of this kind, so it has no share: only what the word matches need stands
                want_ = {'standing': max(round(stands / base * goal[k]), mine[k]) - mine[k]}; want_['standing'] = min(todo, want_['standing']); want_['replaced'] = min(todo - want_['standing'], round(ended / base * goal[k])); want_['later'] = todo - want_['standing'] - want_['replaced']; asked[g, k] = dict(want_, mine=mine[k], goal=goal[k])
                other = {'comment': {'standing': ['later'], 'replaced': ['later'], 'later': []}, 'issue': {'later': ['replaced', 'standing'], 'standing': ['replaced', 'later'], 'replaced': ['later', 'standing']}, 'ask': {'later': ['replaced', 'standing'], 'standing': ['later', 'replaced'], 'replaced': ['later', 'standing']}, 'message': {'later': ['standing', 'replaced'], 'standing': ['later', 'replaced'], 'replaced': ['later', 'standing']}}[k]; take = {c: min(n, every[k, c]) for c, n in want_.items()}
                for c in ('standing', 'replaced', 'later'):  # where a class has too few texts, another one gives them; the comments that are missing come with the padding, all of them later ones
                    for o in other[c]:
                        more_ = min(want_[c] - take[c] if o != c else 0, every[k, o] - take[o]); more_ = max(0, more_); take[o] += more_; want_[c] -= more_
                need = match[k]
                for c in ('later', 'replaced', 'standing'): n = min(need, take[c], outer[k, c]); right[k, c] = n; need -= n
                for c in ('later', 'replaced', 'standing'):  # a matching text must stand outside the scope: one of another class, where the wanted ones all stand inside
                    n = min(need, outer[k, c] - right[k, c]) if k != 'comment' else 0; right[k, c] += n; need -= n
                rest = sum(take.values()) - sum(right[k, c] for c in take); full = min(refuse[k], max(0, rest)) if k == 'comment' else refuse[k]
                for c in ('standing', 'replaced', 'later'): n = min(full, max(0, take[c] - right[k, c]), every[k, c] - right[k, c]); wrong[k, c] = n; full -= n
                for c in ('replaced', 'later', 'standing'): n = min(full, every[k, c] - right[k, c] - wrong[k, c]); wrong[k, c] += n; full -= n
                for what, want__, had_ in (('2', match[k], right), ('3', refuse[k], wrong)):
                    if (n := want__ - sum(had_[k, c] for c in take)) > 0: lack[k, what] = n
            choose = lambda q: ' or '.join(f"(kind = '{k}' and class = '{c}' and nth <= {n})" for (k, c), n in q.items() if n > 0) or 'false'
            sql("begin", f"create temp table two on commit drop as select kind, id, event_seq from (select *, row_number() over (partition by kind, class order by h) as nth from corpus.free where not inside) t where {choose(right)}",
                f"create temp table three on commit drop as select kind, id, event_seq from (select f.*, row_number() over (partition by f.kind, f.class order by f.inside desc, f.h) as nth from corpus.free f where not exists (select from two t where t.kind = f.kind and t.id = f.id and t.event_seq = f.event_seq)) t where {choose(wrong)}",
                f"insert into corpus.adds select {g}, 'v', kind, id, event_seq, 2, {v1} + row_number() over () from two", f"insert into corpus.adds select {g}, 'v', kind, id, event_seq, 3, (select count(*) from corpus.adds where grp = {g} and source = 'v') + row_number() over () from three",
                f"create temp table freed on commit drop as select v.artifact_id::text as id, exists (select from corpus.scoped s where s.source = 'd' and s.id = v.artifact_id::text) as inside, {order(4, 'v.artifact_id::text')} as h from public.document_search v join public.artifacts a on a.id = v.artifact_id where {LIVE} and not exists (select from corpus.adds x where x.grp = {g} and x.source = 'd' and x.id = v.artifact_id::text)",
                f"insert into corpus.adds select {g}, 'd', 'document', id, 0, 2, {d1} + nth from (select id, row_number() over (order by h) as nth from freed where not inside) t where nth <= {dwhole - d1}",
                f"insert into corpus.adds select {g}, 'd', 'document', id, 0, 3, (select count(*) from corpus.adds where grp = {g} and source = 'd') + nth from (select id, row_number() over (order by inside desc, h) as nth from freed f where not exists (select from corpus.adds x where x.grp = {g} and x.source = 'd' and x.id = f.id)) t where nth <= {dreached - dwhole}", "commit")
            for (k, c), n in (right + wrong).items(): chosen[k, c] += n
        did = collections.Counter({(x[0], x[1]): int(x[2]) for x in sql(f"select kind, what, count(*) from corpus.adds where grp = {g} group by 1, 2")}); unlike = [(k, what, did[k, what], q[k] - lack.get((k, what), 0)) for what, q in (('2', match), ('3', refuse)) for k in by if did[k, what] != q[k] - lack.get((k, what), 0)]
        if unlike: sys.exit(f"PROVES NOTHING: row {some[0]['n']} got other texts than were chosen for it: {unlike}")
        pads = dict(right=lack.pop(('comment', '2'), 0), wrong=lack.pop(('comment', '3'), 0))
        lost = [f'{n} {k} {"matching" if what == "2" else "refused"}' for (k, what), n in lack.items()] + ([f'{want - v1 - d1} in scope'] if v1 + d1 < want else []) + ([f"{dwhole - d1 - did['document', '2']} documents matching"] if dwhole - d1 > did['document', '2'] and 'project=' not in first['target'] else [])
        papers = dict(right=max(0, dwhole - d1 - did['document', '2']) if 'project=' in first['target'] else 0, wrong=max(0, dreached - dwhole - did['document', '3']))
        got = {x[0]: int(x[1]) for x in sql(f"select source, count(*) from corpus.adds where grp = {g} group by 1")}; r_, dr = got.get('v', 0), got.get('d', 0); w, dw = v1 + sum(n for (k, what), n in did.items() if what == '2' and k != 'document'), d1 + did['document', '2']; lists = collections.defaultdict(set)
        for source, reach, match in (('v', r_, w), ('d', dr, dw)):
            for a, n, b in s.places(reach, match) if reach else []:
                sql(f"insert into corpus.branches values ({g}, '{source}', {a}, {n}, {reach}, {match}, {quote(b['right'])}, {quote(b['wrong'] or b['right'])})")
                if source == 'v':
                    for x in b['held']:
                        if x in s.own: lists[x].update((a + i) % reach for i in range(n))
        owed[g] = dict(papers=papers, reached=pads['right'] + pads['wrong'], whole=pads['right'], goal=goal, kinds=kinds, lists={s.lex[x]: [s.own[x], len(lists[x])] for x in s.own}, pairs=[[s.lex[x] for x in b['held'][:2]] for b in s.branches], words=[b['right'] for b in s.branches], refused=[b['wrong'] or b['right'] for b in s.branches])
        if lost: short.append((some[0]['n'], lost))
        for r in some: state[r['n']] = dict(query=s.text, found=v1 + d1, word=text)
        print(f"PLANT5 rows {','.join(r['n'] for r in some)}, {mode} {project} {kinds}, {size} words, {text[:70]}: in scope {v1 + d1} of {want}{f' (measured, declared {declared})' if known else f' (declared {declared}, more must stand)' if want != declared else ''}; matching {w} of {whole}, reached {r_} of {reached}{f' and {pads}' + ' comments in the padding' if any(pads.values()) else ''}; documents matching {dw} of {dwhole}, reached {dr} of {dreached}", flush=True)
    if short and not os.environ.get('ALLOW_SHORT'): sys.exit(f'PROVES NOTHING: too few texts for rows {short}; nothing was written')
    index = [i[0] for i in sql(gin)]; said = lambda source, row: f"to_tsvector('simple', {quote(BASE)} || coalesce((select string_agg(x.said, '{APART}' order by x.grp) from (select a.grp, string_agg(case when a.place <= b.whole then b.words else b.refused end, '{APART}' order by b.first) as said from corpus.adds a join corpus.branches b on b.grp = a.grp and b.source = a.source and (a.place - 1 - b.first + b.reached) % b.reached < b.many where a.source = '{source}' and {row} group by a.grp) x) || '{APART}', ''))"
    sql("create index on corpus.adds (source, kind, id, event_seq)", "create index on corpus.branches (grp, source)", "analyze corpus.adds", "analyze corpus.branches", *[f'drop index public.{i.split()[2]}' for i in index], "set session_replication_role = replica", f"update public.search_text_versions v set search = setweight({said('v', 'a.kind = v.kind and a.id = v.id and a.event_seq = v.event_seq')}, (case v.kind when 'issue' then 'A' else 'D' end)::\"char\") || v.search", f"update public.document_search d set search = {said('d', 'a.id = d.artifact_id::text')} || d.search", *index, "vacuum analyze public.search_text_versions", "vacuum analyze public.document_search")
    json.dump(state, open(out, 'w')); json.dump(owed, open(out + '.owed', 'w')); print('CLASSES chosen beside the texts in scope:', ', '.join(f'{k} {c} {n}' for (k, c), n in sorted(chosen.items()))); print(f"PLANTED {len(groups)} searches; short for want of texts: rows {short or 'none'}; lists owed to the padding: {sum(max(0, a - b) for o in owed.values() for a, b in o['lists'].values())} places")
else:
    owed = json.load(open(out + '.owed')); now, last = sql("select count(*), max(event_seq) from public.search_text_versions")[0]; now, target = int(now), part(ROWS); extra = target - now; cut = max(r['as_of'] for r in rows); spans, at = [], 0
    if extra <= 0: print(f'PADDED before: {now} rows of {target}'); sys.exit(0)
    for g, o in owed.items(): spans += spread(int(g), o, extra)
    index = [i[0] for i in sql(gin) if 'search_text_versions' in i[0]]; items = int(sql("select count(distinct id) from public.search_text_versions where kind = 'comment'")[0][0])
    sql("drop table if exists corpus.spans", "create unlogged table corpus.spans (first integer, many integer, words text)", *[f"insert into corpus.spans values {', '.join(f'({a}, {n}, {quote(t)})' for a, n, t in spans[i:i + 400])}" for i in range(0, len(spans), 400)], *[f'drop index public.{i.split()[2]}' for i in index], "set session_replication_role = replica",
        f"""insert into public.search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
        select c.kind, c.id, c.issue_key, c.project_key, 9000000000 + p.k, {last} + 1 + p.k, greatest({quote(cut)}::timestamptz, (select max(started_at) from public.search_text_versions)) + interval '1 day' + p.k * interval '1 millisecond', c.body, c.body_from, c.spec_artifact_id, c.spec_version,
            to_tsvector('simple', {quote(BASE)} || coalesce((select string_agg(s.words, '{APART}') from corpus.spans s where (p.k - s.first + {extra}) % {extra} < s.many) || '{APART}', '')) || to_tsvector('english', c.body)
        from generate_series(0, {extra - 1}) p(k) join (select *, row_number() over (order by id) - 1 as nth from (select distinct on (id) * from public.search_text_versions where kind = 'comment' order by id, event_seq desc) l) c on c.nth = (p.k % {items})::bigint""", "set maintenance_work_mem = '4GB'", *index, "vacuum analyze public.search_text_versions")
    print(f"PADDED {extra} later versions of existing comments, all after {cut}: {sql('select count(*) from public.search_text_versions')[0][0]} rows of {target}; {len(spans)} spans of words")
