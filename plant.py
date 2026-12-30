"""plant.py <dsn> <replay.json> <count.jsonl> <planted.json> <number of the fixture> [<try>]: gives each search the number of word matches that production's had.
The generated texts have no rare words, so a short search matches thousands of them. A search that matches a twentieth
more than its row wants, or less than it, gets a word of its own in place of its last one, or of its last ones where
too few texts hold the others. That word is added to the match vectors of as many texts as the row wants, chosen by chance
among the texts of the search's kinds and project, at its past time, that hold its other words. What a text says does not
change: this is an index-only fixture. A query keeps its number of words. The vectors for the meaning are fitted afterwards."""
import collections, csv, json, os, subprocess, sys, urllib.parse as u
dsn, path, counted, out = sys.argv[1:5]; rows = json.load(open(path)); count = {c['n']: c for c in map(json.loads, open(counted))}
state = json.load(open(out)) if os.path.exists(out) else {}
def sql(*texts):
    done = subprocess.run(['psql', dsn, '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t', *[a for t in texts for a in ('-c', t)]], capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:400]} in {texts[-1][:200]}')
    return [line.split('\t') for line in done.stdout.splitlines() if line.strip()]
quote = lambda s: "'" + s.replace("'", "''") + "'"
KINDS = ['issue', 'document', 'comment', 'ask', 'message']; groups = collections.defaultdict(list)
for r in rows: groups[(r['query'], r['project'], r['kinds'], r['by_words'], r['mode'])].append(r)
def texts(some, common, new):
    first = min(some, key=lambda r: r['as_of']); q = u.parse_qs(u.urlsplit(first['target']).query); chosen = KINDS if first['kinds'] == 'all' else first['kinds'].split(','); cut = quote(first['as_of'])
    match = (f"and s.search @@ websearch_to_tsquery('english', {quote(common)}) " if common else '') + (f"and not s.search @@ {quote(new)}::tsquery" if new else ''); of = f"and s.project_key = {quote(q['project'][0])}" if 'project' in q else ''; parts = []
    versions = [k for k in chosen if k != 'document']
    if versions: parts.append(f"""select 'v' as source, s.kind, s.id, s.event_seq from public.search_text_versions s where s.kind in ({','.join(map(quote, versions))}) and s.started_at <= {cut} {of} {match}
        and not exists (select from public.search_text_versions n where n.kind = s.kind and n.id = s.id and n.event_seq > s.event_seq and n.started_at <= {cut}) and not exists (select from public.search_text_versions_spec p where p.id = s.id and s.kind = 'issue')""")
    if 'document' in chosen: parts.append(f"""select 'd' as source, 'document' as kind, s.artifact_id::text as id, 0 as event_seq from public.document_search s join public.artifacts a on a.id = s.artifact_id left join public.issues i on i.key = a.issue_key
        where s.created_at <= {cut} {of.replace('s.project_key', 'coalesce(i.project_key, a.project_key)')} {match}""")
    return ' union all '.join(parts)
planted = topped = kept = 0
for (query, project, kinds, want, mode), some in groups.items():
    have = [count[r['n']]['total_by_words'] or 0 for r in some]; held = state.get(some[0]['n'], {}).get('word'); size = some[0]['words']
    lack = max([0] + [r['matching'] - (count[r['n']]['total'] or 0) for r in some if r['union_known']]) if len(sys.argv) > 6 and int(sys.argv[6]) >= 2 else 0
    if not want or lack > max(5, some[0]['matching'] / 20): lack = 0  # words close a small gap that no vector closes, and never give one to a search that matches none
    if held or lack: extra = max(want - min(have), lack, 0) if held else want + lack; extra += extra // 10
    elif min(have) < want or max(have) > (max(1.05 * want, want + 5) if want else 0) or ' OR ' in query or len(query.split()) != size: extra = want
    else:
        for r in some: state[r['n']] = dict(query=query, found=min(have), word=None)
        kept += 1; continue
    if held and not extra: continue
    word = held or f"q{int(sys.argv[5])}z{int(some[0]['n']):04d}"; words = [w for w in query.split() if w != 'OR']; common = [w for w in words[:-1] if w != word] if ' OR ' not in query else []
    if not held:
        while common and int(sql(f"select count(*) from ({texts(some, ' '.join(dict.fromkeys(common)), None)}) t")[0][0]) < want: common.pop()
        common = common[:size - 1]; query = ' '.join(common + [word] * (size - len(common)))
    parsed = int(sql(f"select count(*) from ts_parse('default', {quote(query)}) where tokid <> 12")[0][0])
    if parsed != size: sys.exit(f"PROVES NOTHING: PostgreSQL reads {parsed} words in the query of row {some[0]['n']} and not {size}")
    if len(query.split()) != size: sys.exit(f"PROVES NOTHING: row {some[0]['n']} would have {len(query.split())} words and not {size}")
    got = {}
    if extra:
        lines = sql("begin", "set local session_replication_role = replica", f"create temp table pick on commit drop as select * from ({texts(some, ' '.join(dict.fromkeys(common)), word)}) t order by md5(id || {quote(word)}) limit {extra}",
            f"update public.search_text_versions v set search = v.search || to_tsvector('simple', {quote(word)}) from pick p where p.source = 'v' and v.kind = p.kind and v.id = p.id and v.event_seq = p.event_seq",
            f"update public.document_search d set search = d.search || to_tsvector('simple', {quote(word)}) from pick p where p.source = 'd' and d.artifact_id = p.id::uuid", "select 'PICKED', kind, count(*) from pick group by 2 order by 2", "commit")
        got = {g[1]: int(g[2]) for g in lines if g[0] == 'PICKED'}
    for r in some: state[r['n']] = dict(query=query, found=(min(have) if held else 0) + sum(got.values()), word=word)
    planted += not held; topped += bool(held)
    print(f"PLANT {'more ' if held else ''}rows {','.join(r['n'] for r in some)}, {mode} {project} {kinds}, {size} words: {word} in {sum(got.values())} of {extra} texts {got}, beside {len(common)} words of theirs; matched {max(have)}, want {want}", flush=True)
# outside the scope: the keyword index finds a word in every kind, project and version, and the search reads each of those rows before it drops it.
# word_matches_any_scope is production's count of them, where the table has it. The texts that make it up here get every word of the query.
anywhere = {r['n']: int(r['word_matches_any_scope']) for r in csv.DictReader(open(os.environ['MIX']), delimiter='\t') if r.get('word_matches_any_scope')} if os.environ.get('MIX') else {}; outside = 0
for (query, project, kinds, want, mode), some in groups.items():
    most = max([anywhere.get(r['n'], 0) for r in some]); now = state.get(some[0]['n'], {}).get('query') or query
    if not most: continue
    held = int(sql(f"select count(*) from public.search_text_versions where search @@ websearch_to_tsquery('english', {quote(now)})")[0][0]); extra = most - held
    if extra <= max(5, most / 50): continue
    scope = ' and '.join(f"not exists (select from ({texts([r], None, None)}) i where i.kind = v.kind and i.id = v.id and i.event_seq = v.event_seq)" for r in {r['as_of']: r for r in some}.values())
    got = int(sql("begin", "set local session_replication_role = replica", f"create temp table far on commit drop as select v.kind, v.id, v.event_seq from public.search_text_versions v where not v.search @@ websearch_to_tsquery('english', {quote(now)}) and {scope} order by md5(v.id || v.event_seq || {quote(now)}) limit {extra}",
        f"update public.search_text_versions v set search = v.search || to_tsvector('english', {quote(now)}) from far f where v.kind = f.kind and v.id = f.id and v.event_seq = f.event_seq", "select 'FAR ' || count(*) from far", "commit")[-2][0].split()[-1])
    outside += 1; print(f"PLANT OUTSIDE rows {','.join(r['n'] for r in some)}, {mode} {project} {kinds}: {got} of {extra} texts outside the scope; the words matched {held} texts of every scope, production {most}", flush=True)
if planted or topped or outside:
    for table in ('search_text_versions', 'document_search'): sql(f'vacuum analyze public.{table}')
json.dump(state, open(out, 'w')); print(f'PLANTED {planted} searches anew, {topped} given more, {kept} keep their words, {outside} planted outside their scope'); sys.exit(3 if planted or topped or outside else 0)
