"""words-ever.py: run by words2.py (then=words-ever.py), after its set-up. The count before anything is built: if a word that leaves a document kept a row, how many changed documents would a past-time search still open, and how many rows would that add?
Searches: all recorded ones that include documents and ask for a time at least <days=1> day back, each different one once, beside it how often it was recorded; none is left out for its time or its outcome.
A changed document has a newest version later than the time asked for and an older one from before it; today each of them is opened. It stays a candidate if EVERY word of the loosened search stood in ANY of its versions, skipped ones too. Loosened as the program does it: what is excluded goes, neighbours become and, or stays or. A search that only excludes opens all, as today.
The rows: for <sample=1500> documents with more than one version, drawn by a hash, the different words of all their versions less those of the newest.
No word is printed. Good: at most <most_open=300> documents opened in 19 of 20 searches, and at most 20 % more rows."""
import collections
MOST_OPEN = int(opt.get('most_open', 300)); DAYS_ = float(opt.get('days', 1)); par = 'set max_parallel_workers_per_gather = 8; set max_parallel_workers = 16; set work_mem = \'256MB\'; '
newest_ = psql("select max(created_at) from z_places.documents").strip(); often, asked = collections.Counter(), {}
for r in want:
    if float(r.get('age_seconds', 0)) >= DAYS_ * 86400: k = (r['query'], r['target'], r['as_of']); often[k] += 1; asked.setdefault(k, r)
if opt.get('numbers'): asked = {(r['query'], r['target'], r['as_of']): r for r in want if str(r['n']) in opt['numbers'].split(',')}; often = collections.Counter(asked.keys())
if not asked: stop('no old search is here')
LOOSE = "case when querytree(q.tsq) in ('T', '') then null else regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery end"; loose = {}
for k, r in asked.items(): loose[k] = psql(BEGIN + f"prepare z_l{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect coalesce(({LOOSE})::text, '') from q;\nexecute z_l({args(r)[1]});\nrollback;\n").strip('\n')
words_ = sorted({w for v in loose.values() for w in re.findall(r"'((?:[^']|'')*)'", v)}); t0 = time.time()
if not words_: stop('no word in any search')
listed_ = 'array[' + ', '.join("'" + w + "'" for w in words_) + ']::text[]'
psql(f"""{par}drop table if exists z_places.ever, z_places.ever_docs;
create table z_places.ever_docs as select v.artifact_id, count(*)::int as versions, count(*) filter (where v.search is null)::int as unread from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id and a.kind = 'doc' where v.markdown is not null group by 1 having count(*) > 1;
create table z_places.ever as select x.artifact_id, array_agg(distinct x.word) as words from (select v.artifact_id, u.word from public.artifact_versions v join z_places.ever_docs e using (artifact_id) cross join lateral unnest(tsvector_to_array(v.search)) u(word) where v.markdown is not null and u.word = any({listed_})) x group by 1;
alter table z_places.ever add primary key (artifact_id); analyze z_places.ever; analyze z_places.ever_docs;""")
print(f"DOCUMENTS with more than one version: {psql('select count(*), sum(versions), max(versions), count(*) filter (where unread > 0) from z_places.ever_docs').strip().split(chr(9))} (documents, their versions, the most of one, those with a version without words) | {len(words_)} different words in {len(asked)} searches, recorded {sum(often.values())} times | read in {time.time() - t0:.0f} s", flush=True)
seen = {w: int(n) for w, n in (l.split('\t') for l in psql(f"{par}select w, (select count(distinct no) from z_places.document_words d where d.word = w collate \"C\") from unnest({listed_}) w;").split('\n') if l)}
rows_ = []
for k, r in sorted(asked.items(), key=lambda x: int(x[1]['n'])):
    project, cut_ = args(r)[0], q(r['as_of']); v = loose[k]; names = re.findall(r"'((?:[^']|'')*)'", v); part = f"from z_places.documents d join public.artifacts a on a.id = d.artifact_id and a.kind = 'doc' cross join lateral (select n.search from public.artifact_versions n where n.artifact_id = a.id and n.markdown is not null and n.created_at <= {cut_} order by n.number desc limit 1) o left join z_places.ever e on e.artifact_id = d.artifact_id where d.created_at > {cut_} and ({q(project)} = '' or a.project_key = {q(project)})"
    ok = 'true' if not v else f"coalesce(array_to_tsvector(e.words), ''::tsvector) @@ {q(v)}::tsquery"; held = 'true' if not v else f"o.search @@ {q(v)}::tsquery"
    x = [int(n) for n in psql(f"{par}select count(*), count(*) filter (where {ok}), count(*) filter (where {held}), count(*) filter (where {held} and not {ok}), coalesce(sum(pg_column_size(o.search)) filter (where {ok}), 0) {part};").strip().split('\t')]
    found = int(psql(BEGIN + prepared('F', r, 'select count(*)') + f"execute z_d({args(r)[1]});\nrollback;\n").strip().split('\t')[0]); rare = min((seen.get(n, 0) for n in names), default=None)
    y = dict(kind='ever', n=str(r['n']), often=often[k], days=round(float(r['age_seconds']) / 86400, 1), project=bool(project), words=len(names), rarest=rare, either='|' in v, only_excludes=not v, today=x[0], open=x[1], all_words=x[2], lost=x[3], bytes=x[4], found=found); rows_.append(y); out.write(json.dumps(y) + '\n'); out.flush()
    print(f"EVER {y['n']} (recorded {y['often']} times), {y['days']} days back, {'one project' if project else 'every project'}: {len(names)} words{', with or' if y['either'] else ''}{', only excludes' if not v else ''}, the rarest in {rare if rare is None else format(rare, ',')} documents | opened today {x[0]:,} | would be opened {x[1]:,}, {x[4] / 1e6:.1f} MB | older versions that hold all the words {x[2]:,} | of these left out {x[3]:,} | the whole search finds {found:,}", flush=True)
at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)] if v else None
def group(name, some, times=False):
    if not some: print(f'GROUP {name}: none'); return
    v = [y['open'] for y in some for _ in range(y['often'] if times else 1)]; t = [y['today'] for y in some for _ in range(y['often'] if times else 1)]
    print(f"GROUP {name}: {len(v)} | opened today, middle {at(t, .5):,}, 19 of 20 at most {at(t, .95):,} | would be opened, middle {at(v, .5):,}, 19 of 20 at most {at(v, .95):,}, most {max(v):,} | at most {MOST_OPEN}: {sum(a <= MOST_OPEN for a in v)} of {len(v)}", flush=True)
group('all, each once', rows_); group('all, as often as recorded', rows_, True); few = [y for y in rows_ if y['found'] <= 20]; group('few matches, at most 20', few); group('many matches, more than 20', [y for y in rows_ if y['found'] > 20])
group('one word', [y for y in rows_ if y['words'] == 1]); group('only excludes', [y for y in rows_ if y['only_excludes']]); group('the rarest word in more than 5,000 documents', [y for y in rows_ if (y['rarest'] or 0) > 5000])
s = psql(f"""{par}with chosen as materialized (select artifact_id, versions from z_places.ever_docs order by md5(artifact_id::text || 'ever') limit {int(opt.get('sample', 1500))}), each_one as (select s.artifact_id, count(distinct u.word) as n from chosen s join public.artifact_versions v using (artifact_id) cross join lateral unnest(tsvector_to_array(v.search)) u(word) where v.markdown is not null group by 1)
 select count(*), avg(s.versions), avg(e.n), avg(length(d.search)), avg(e.n - length(d.search)), (select count(*) from z_places.ever_docs), (select reltuples from pg_class where oid = 'z_places.document_words'::regclass) from chosen s join each_one e using (artifact_id) join z_places.documents d using (artifact_id);""").strip().split('\t'); s = [float(a) for a in s]
more = s[4] * s[5] / s[6]; print(f"ROWS, from {s[0]:,.0f} documents with {s[1]:.1f} versions on average: {s[2]:,.0f} different words in all versions, {s[3]:,.0f} in the newest, so {s[4]:,.0f} rows more for each | for all {s[5]:,.0f} of them {s[4] * s[5] / 1e6:.1f} million rows beside {s[6] / 1e6:.1f} million: {100 * more:+.1f} %", flush=True)
worst = at([y['open'] for y in rows_ for _ in range(y['often'])], .95); lost = sum(y['lost'] for y in rows_); out.write(json.dumps(dict(kind='rows', sample=s, more=more)) + '\n')
print(f"THE COUNT: {'GOOD' if worst <= MOST_OPEN and more <= .2 and not lost else 'NOT GOOD'} | 19 of 20 open at most {MOST_OPEN}: {'yes' if worst <= MOST_OPEN else 'NO'} ({worst:,}) | at most 20 % more rows: {'yes' if more <= .2 else 'NO'} ({100 * more:.1f} %) | older versions that hold all the words and would be left out: {lost}", flush=True)
psql('drop table z_places.ever, z_places.ever_docs;'); sys.exit(1 if lost else 0)
