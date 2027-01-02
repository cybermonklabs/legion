"""words-pushed.py <list> <folder> db= [steps=<200>] [cold=<60>] [warm=<100>]: the step of pull request 21899 with its own statements (words-pushed.sql, only the names of the tables changed) beside the step of the load test, on other documents, in turns, by one writer. Kinds of versions as in the load: 73 of 100 at a random place, 15 at the top, 8 several versions, 3 rolled back first, 1 removed and made again.
The load test hands both word lists to its statements; the pushed step reads them from the versions in each of its statements. z_places.versions stands for artifact_versions: the same column, kept outside the row and packed in the same way.
COLD: the versions are put out of memory before the step, as when the older version has not been read for long. The log is without whole pages. Rule: within 47 ms in the middle and 77 ms for 95 of 100."""
import json, os, re, statistics as S, subprocess, sys, time, urllib.parse as U
HERE = os.path.dirname(os.path.abspath(__file__)); opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def psql(text, file=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:400], flush=True); sys.exit(1)
    return g.stdout.strip()
parts = dict(re.findall(r'^-- (\w+)Query\n(.*?);\s*$', open(os.path.join(HERE, 'words-pushed.sql')).read(), re.M | re.S)); assert sorted(parts) == ['deleteDocumentWords', 'insertDocumentWords', 'numberDocumentWords', 'switchDocumentWords'], sorted(parts)
def named(t):
    for a, b in (('artifact_versions', 'z_places.versions'), ('document_search', 'z_places.documents'), ('document_words_no', 'z_places.next_words_no'), ('document_words', 'z_places.document_words'), ('artifact_version_search', 'z_places.artifact_version_search')): t = re.sub(r'(?<![\w.])' + a + r'\b', b, t)
    return t
N, D, I, W = (named(parts[k + 'DocumentWords']) for k in ('number', 'delete', 'insert', 'switch')); reads = ['select count(*) from (' + re.search(r'using \((.*?)\) changed', D, re.S).group(1) + ') x', 'select count(*) from (' + re.search(r'from \(\s*(select u\.lexeme.*?)\) u\s+cross join lateral generate_series', I, re.S).group(1) + ') x']
packed = psql("select attstorage::text || ' ' || coalesce(nullif(attcompression::text, ''), 'as the server says') from pg_attribute where attrelid = 'public.artifact_versions'::regclass and attname = 'search'").split(' ', 1)
psql(f"""set client_min_messages = error; create or replace function z_places.artifact_version_search(p_search tsvector) returns tsvector language sql immutable parallel safe as 'select p_search';
drop table if exists z_places.versions, z_places.pushed; create table z_places.versions (artifact_id uuid not null, number int not null, search tsvector, unique (artifact_id, number)) with (autovacuum_enabled = off); alter table z_places.versions alter column search set storage {dict(x='extended', e='external', m='main', p='plain')[packed[0]]};
create table z_places.pushed (o int generated always as identity, at timestamptz, artifact_id uuid, kind text, sort text, words int, wrote int, gone int, number_ms float8, delete_ms float8, insert_ms float8, switch_ms float8, commit_ms float8, read_ms float8, log bigint);
create or replace procedure z_places.pushed_step(doc uuid, i bigint, v_kind text, v_sort text) language plpgsql as $p$
declare old z_places.documents; fresh tsvector; saves int := 1; v_no int; v_number int; t timestamptz[]; l pg_lsn; n int; gone int; r record; begin
  select * into old from z_places.documents where artifact_id = doc; if old.words_version is distinct from old.number then raise exception 'a document without its rows'; end if;
  insert into z_places.versions values (doc, old.number, old.search) on conflict (artifact_id, number) do update set search = excluded.search; fresh := z_places.edit_at(old.search, i, v_kind = 'at the top'); if v_kind = 'several versions' then saves := 2 + floor(random() * 3)::int; end if; commit;
  if v_kind = 'removed' then
    delete from z_places.documents where artifact_id = doc; delete from z_places.versions where artifact_id = doc; perform z_places.step_rows(old.words_no, old.search, ''::tsvector); commit;
    insert into z_places.documents (artifact_id, number, created_at, search, project_key, owner, parties) values (doc, old.number + 1, old.created_at, fresh, old.project_key, old.owner, old.parties); insert into z_places.versions values (doc, old.number + 1, fresh); commit;
  else for k in 1..saves loop if k > 1 then fresh := z_places.edit_at(fresh, i + k, false); end if; update z_places.documents set search = fresh, number = number + 1 where artifact_id = doc; insert into z_places.versions values (doc, old.number + k, fresh) on conflict (artifact_id, number) do update set search = excluded.search; commit; end loop; end if;
  v_number := old.number + saves;
  if v_sort = 'cold' then perform z_places.pg_buffercache_evict_relation(x) from unnest(array['z_places.versions'::regclass, (select reltoastrelid::regclass from pg_class where oid = 'z_places.versions'::regclass), (select indexrelid::regclass from pg_index where indrelid = 'z_places.versions'::regclass), (select indexrelid::regclass from pg_index where indrelid = (select reltoastrelid from pg_class where oid = 'z_places.versions'::regclass))]) x; commit; end if;
  for again in reverse (v_kind = 'rolled back')::int..0 loop
    t[1] := clock_timestamp(); l := pg_current_wal_insert_lsn(); if not pg_try_advisory_xact_lock(7377, hashtext(doc::text)) then raise exception 'held'; end if;
    execute $n${N}$n$ into v_no using doc, v_number; if v_no is null then raise exception 'no number'; end if; t[2] := clock_timestamp();
    execute $n${D}$n$ using doc, v_number, v_no; get diagnostics gone = row_count; t[3] := clock_timestamp();
    execute $n${I}$n$ using doc, v_number, v_no; get diagnostics n = row_count; t[4] := clock_timestamp();
    execute $n${W}$n$ using doc, v_number, v_no; if not found and false then null; end if; t[5] := clock_timestamp(); if again = 1 then rollback; else commit; end if; t[6] := clock_timestamp();
  end loop;
  insert into z_places.pushed (at, artifact_id, kind, sort, words, wrote, gone, number_ms, delete_ms, insert_ms, switch_ms, commit_ms, log) select t[1], doc, v_kind, v_sort, length(fresh), n, gone, extract(epoch from t[2] - t[1]) * 1000, extract(epoch from t[3] - t[2]) * 1000, extract(epoch from t[4] - t[3]) * 1000, extract(epoch from t[5] - t[4]) * 1000, extract(epoch from t[6] - t[5]) * 1000, pg_current_wal_insert_lsn() - l; commit;
  if (select words_version is distinct from number or words_no is distinct from v_no from z_places.documents where artifact_id = doc) then raise exception 'the version was not switched'; end if;
  t[1] := clock_timestamp(); execute $n${reads[0]}$n$ into n using doc, v_number; execute $n${reads[1]}$n$ into n using doc, v_number; update z_places.pushed set read_ms = extract(epoch from clock_timestamp() - t[1]) * 1000 where o = (select max(o) from z_places.pushed); commit; end $p$;""")
steps, cold, warm = (int(opt.get(k, v)) for k, v in (('steps', 200), ('cold', 60), ('warm', 100))); need = 2 * steps + cold + warm
docs = psql(f"select artifact_id from (select t.artifact_id, min(md5(t.turn || 'pushed')) as place from z_places.turns t join z_places.documents d using (artifact_id) where d.words_version = d.number and d.search is not null group by 1) x order by place limit {need}").split(); print(f'PUSHED STEP: {len(docs)} different documents of {need}, each used once; the word lists are kept as {packed}', flush=True)
if len(docs) < need: print('TOO FEW DOCUMENTS'); sys.exit(2)
import random; draw = random.Random(7377); kind = lambda: (lambda c: 'at the top' if c < .15 else 'several versions' if c < .23 else 'rolled back' if c < .26 else 'removed' if c < .27 else 'at a random place')(draw.random())
mine = lambda d, j, k: f"call z_places.write_kind('{d}', {j}, null, 9, '{k}');"; theirs = lambda d, j, k, s: f"call z_places.pushed_step('{d}', {j}, '{k}', '{s}');"
psql("alter table z_places.document_words set (autovacuum_enabled = off); alter system set full_page_writes = off; select pg_reload_conf();")
try:
    psql('checkpoint;'); psql('\n'.join((mine(docs.pop(), 9000000 + j, kind()) if j % 2 else theirs(docs.pop(), 9000000 + j, kind(), 'warming')) for j in range(warm))); began = psql('select clock_timestamp()'); text = []
    for j in range(steps): k = kind(); pair = [mine(docs.pop(), 9100000 + j, k), theirs(docs.pop(), 9200000 + j, k, 'in memory')]; text += pair if j % 2 else pair[::-1]
    psql('\n'.join(text)); psql('\n'.join(theirs(docs.pop(), 9300000 + j, kind(), 'cold') for j in range(cold)))
finally: psql("alter system reset full_page_writes; select pg_reload_conf(); alter table z_places.document_words reset (autovacuum_enabled);")
rows = [json.loads(x) for x in psql(f"select to_jsonb(x) from (select 'mine' as sort, kind, words, wrote, gone, insert_ms + delete_ms + last_ms + commit_ms as ms, null::float8 as number_ms, delete_ms, insert_ms, last_ms as switch_ms, commit_ms, null::float8 as read_ms, insert_log + delete_log + last_log as log from z_places.writes where at >= '{began}' and process = 9 union all select sort, kind, words, wrote, gone, number_ms + delete_ms + insert_ms + switch_ms + commit_ms, number_ms, delete_ms, insert_ms, switch_ms, commit_ms, read_ms, log from z_places.pushed where at >= '{began}') x").splitlines()]
for r in rows: out.write(json.dumps(dict(r, step='pushed')) + '\n')
out.flush(); at = lambda v, q: sorted(v)[max(0, -(-int(len(v) * q * 1000) // 1000) - 1)]; ok = {}
for name, sort in (("MY STEP", 'mine'), ("THE PUSHED STEP, versions in memory", 'in memory'), ("THE PUSHED STEP, versions put out of memory", 'cold')):
    for k in (None, 'at a random place', 'at the top', 'several versions', 'rolled back', 'removed'):
        g = [r for r in rows if r['sort'] == sort and k in (None, r['kind'])]
        if not g: continue
        m = lambda key: S.median(r[key] or 0 for r in g); v = [r['ms'] for r in g]
        print(('' if k is None else '  ') + f"{name}{'' if k is None else ', ' + k}: {len(g)} steps | middle {S.median(v):.1f} ms, 95 of 100 within {at(v, .95):.1f}, largest {max(v):.1f} | middles: number {m('number_ms'):.1f}, delete {m('delete_ms'):.1f}, insert {m('insert_ms'):.1f}, switch {m('switch_ms'):.1f}, commit {m('commit_ms'):.1f}; reading both lists twice by itself {m('read_ms'):.1f} | words {S.mean(r['words'] for r in g):.0f}, written {S.mean(r['wrote'] for r in g):.0f}, gone {S.mean(r['gone'] for r in g):.0f} | log {S.mean(r['log'] for r in g) / 1048576:.3f} MB", flush=True)
        if k is None: ok[sort] = S.median(v) <= 47 and at(v, .95) <= 77
print('THE PUSHED STEP KEEPS 47 AND 77 ms:', '| '.join(f"{s}: {'yes' if v else 'NO'} " for s, v in ok.items()), flush=True)
