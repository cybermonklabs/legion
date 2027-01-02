"""words-step.py <recorded searches, not read> <folder> db=<database> form=a|b [saves=300] [words=2855]: what the write of one version costs in the last form of W (words-build.sql).
ONE transaction for each version: the new rows, then the old rows go (by the old version's words), then the documents' own row gets the number and the version (words_no, words_version).
Before it, in a transaction of its own, the save as today's program does it: the new words and the new version into the documents' row.
a: words_no has an index. b: it has none, so the last step can stay in its page (docs.py-like words.py final=a|b makes or drops the indexes; here it is checked).
It gives time and log of each part, for a document of 12,000 words, one of 1 MB, and for <saves> documents that have <words> different words on average; then it shows what a save of the same document waits for."""
import os, re, subprocess, sys, threading, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); base = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DSN = U.urlunsplit(base._replace(path='/' + opt['db'])); bad = []; F = opt['form']
def psql(sql, may=False):
    r = subprocess.run(['psql', DSN, '-XqAt', '-F', ' ', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True)
    if r.returncode and not may: print('PROVES NOTHING: a statement failed:', re.sub(r"'[^']{24,}'", "'…'", r.stderr)[:400]); sys.exit(2)
    return r.stdout.strip() if not r.returncode else 'REFUSED ' + r.stderr.strip()[:160]
def told(sql, limit=3600):
    r = subprocess.run(['psql', DSN, '-XqAt', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True, timeout=limit)
    for l in (r.stdout + r.stderr).split('\n'):
        if l.strip() and 'CONTEXT' not in l and 'NOTICE' not in l and not l.startswith(' '): print(re.sub(r'^psql:[^ ]* *', '', l).replace('WARNING:  ', '')[:400], flush=True)
    if r.returncode: bad.append(sql[:40])
PROCEDURES = r"""
create table if not exists z_places.writes (o bigint generated always as identity, at timestamptz, due timestamptz, artifact_id uuid, process int, words int, wrote int, gone int, save_ms numeric, insert_ms numeric, delete_ms numeric, last_ms numeric, commit_ms numeric, save_log bigint, insert_log bigint, delete_log bigint, last_log bigint);
create or replace function z_places.put_rows(v_no int, v_words tsvector) returns int language plpgsql as $$ declare n int; begin
  insert into z_places.document_words select u.lexeme, v_no, case when u.positions is null then '' when 'D' = all (u.weights) then array_to_string(u.positions[s:s + 63], ',')
    else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions[s:s + 63], u.weights[s:s + 63]) with ordinality p(at, weight, n)) end
    from unnest(v_words) u cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) s;
  get diagnostics n = row_count; return n; end $$;
create or replace function z_places.take_rows(v_no int, v_words tsvector) returns int language plpgsql as $$ declare n int; begin
  delete from z_places.document_words w using unnest(v_words) u where w.word = u.lexeme collate "C" and w.no = v_no; get diagnostics n = row_count; return n; end $$;
create or replace function z_places.edit(v_words tsvector, i bigint) returns tsvector language sql stable as $$ select to_tsvector('english', 'line ' || i || ' put in near the top') || v_words $$;
create table if not exists z_places.leased (at timestamptz, artifact_id uuid);
create or replace procedure z_places.write_version(doc uuid, i bigint, v_due timestamptz default null, v_process int default 0) language plpgsql as $$
declare old z_places.documents; fresh tsvector; v_new int; n int; gone int; t timestamptz[]; l pg_lsn[]; begin
  -- the document's lease, tried and not waited for; it is held over the save and the step, since the old rows are found by the words of the version before
  if not pg_try_advisory_lock(7377, hashtext(doc::text)) then insert into z_places.leased values (now(), doc); commit; return; end if;
  select * into old from z_places.documents where artifact_id = doc; fresh := z_places.edit(old.search, i); commit;
  t[1] := clock_timestamp(); l[1] := pg_current_wal_insert_lsn();
  update z_places.documents set search = fresh, number = number + 1 where artifact_id = doc; commit;
  t[2] := clock_timestamp(); l[2] := pg_current_wal_insert_lsn();
  v_new := nextval('z_places.next_words_no'); n := z_places.put_rows(v_new, fresh);
  t[3] := clock_timestamp(); l[3] := pg_current_wal_insert_lsn();
  gone := z_places.take_rows(old.words_no, old.search);
  t[4] := clock_timestamp(); l[4] := pg_current_wal_insert_lsn();
  update z_places.documents set words_no = v_new, words_version = old.number + 1 where artifact_id = doc;
  t[5] := clock_timestamp(); l[5] := pg_current_wal_insert_lsn(); commit; t[6] := clock_timestamp();
  insert into z_places.writes (at, due, artifact_id, process, words, wrote, gone, save_ms, insert_ms, delete_ms, last_ms, commit_ms, save_log, insert_log, delete_log, last_log) values (t[2], v_due, doc, v_process, length(fresh), n, gone,
    extract(epoch from t[2] - t[1]) * 1000, extract(epoch from t[3] - t[2]) * 1000, extract(epoch from t[4] - t[3]) * 1000, extract(epoch from t[5] - t[4]) * 1000, extract(epoch from t[6] - t[5]) * 1000, l[2] - l[1], l[3] - l[2], l[4] - l[3], l[5] - l[4]); commit; perform pg_advisory_unlock(7377, hashtext(doc::text)); end $$;
create or replace procedure z_places.write_many(what text) language plpgsql as $$ declare one record; i bigint := 0; begin for one in execute what loop i := i + 1; call z_places.write_version(one.artifact_id, i); end loop; end $$;
"""
if __name__ != '__main__': raise SystemExit
psql(PROCEDURES); DOC = lambda n: f"md5('z-large-{n}')::uuid"
have = psql("select count(*) from pg_indexes where schemaname = 'z_places' and indexname in ('documents_words_no', 'documents_behind')")
if have != {'a': '2', 'b': '0'}[F]: print('PROVES NOTHING: form', F, 'and', have, 'of its two indexes stand'); sys.exit(2)
print('FORM', F, '| SETTINGS', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('server_version', 'full_page_writes', 'wal_compression', 'synchronous_commit', 'autovacuum', 'shared_buffers', 'debug_io_direct', 'checkpoint_timeout', 'max_wal_size')"))
psql("""create table if not exists z_places.lengths as select d.artifact_id, length(d.search) as n from z_places.documents d join public.artifacts a on a.id = d.artifact_id where a.kind = 'doc' and a.slug not like 'z-large-%';""")
mean = int(opt.get('words', 2855)); saves = int(opt.get('saves', 300)); least = psql(f"select coalesce(min(n) filter (where a >= {mean} and o >= {saves}), (select min(n) from (select n from z_places.lengths order by n desc limit {saves}) y)) from (select n, avg(n) over w as a, row_number() over w as o from z_places.lengths window w as (order by n desc rows unbounded preceding)) x")
LINE = """select 'PART {name} | {n}' || count(*) || ' versions, different words on average ' || round(avg(words)) || ', rows written ' || round(avg(wrote)) || ', rows gone ' || round(avg(gone)) || ' | ms, middle and largest: the save ' || round(percentile_cont(.5) within group (order by save_ms)::numeric, 1) || ' ' || round(max(save_ms), 1) || ', new rows ' || round(percentile_cont(.5) within group (order by insert_ms)::numeric, 1) || ' ' || round(max(insert_ms), 1) || ', old rows go ' || round(percentile_cont(.5) within group (order by delete_ms)::numeric, 1) || ' ' || round(max(delete_ms), 1) || ', last step ' || round(percentile_cont(.5) within group (order by last_ms)::numeric, 2) || ' ' || round(max(last_ms), 1)
 || ', whole transaction ' || round(percentile_cont(.5) within group (order by insert_ms + delete_ms + last_ms + commit_ms)::numeric, 1) || ' ' || round(max(insert_ms + delete_ms + last_ms + commit_ms), 1) || ' | kB of log on average: the save ' || round(avg(save_log) / 1024) || ', new rows ' || round(avg(insert_log) / 1024) || ', old rows go ' || round(avg(delete_log) / 1024) || ', last step ' || round(avg(last_log) / 1024, 1) from z_places.writes where o > {since};"""
def part(name, sql, n=''):
    since = psql('select coalesce(max(o), 0) from z_places.writes'); before = psql("select n_tup_upd, n_tup_hot_upd from pg_stat_all_tables where relid = 'z_places.documents'::regclass").split(); told(sql); told(LINE.format(name=f'{F}, {name}', n=n, since=since)); time.sleep(1.5)
    after = psql("select n_tup_upd, n_tup_hot_upd from pg_stat_all_tables where relid = 'z_places.documents'::regclass").split(); wrong = psql(f"select count(*) from z_places.writes where o > {since} and gone = 0"); ups, hot = int(after[0]) - int(before[0]), int(after[1]) - int(before[1])
    print(f'  updates of the documents\' rows {ups}, each version has two; of them stayed in the page {hot}', flush=True)
    if wrong != '0': bad.append('a removal took no row'); print('  A REMOVAL TOOK NO ROW in', wrong)
for n, name in ((14, 'a document of 12,000 words'), (1, 'a document of 1 MB')):
    part(name + ', first', f'call z_places.write_version({DOC(n)}, 1);'); part(name + ', right after a checkpoint', f'checkpoint; call z_places.write_version({DOC(n)}, 2);'); part(name + ', again', f'call z_places.write_version({DOC(n)}, 3); call z_places.write_version({DOC(n)}, 4);')
many = f"select artifact_id from z_places.lengths where n >= {least} order by md5(artifact_id::text || '{F}') limit {saves}"
part(f'different documents of {least} different words and more, right after a checkpoint', f'checkpoint; call z_places.write_many($q${many}$q$);'); part('the same documents again', f'call z_places.write_many($q${many}$q$);')
told("vacuum (analyze) z_places.document_words; vacuum (analyze) z_places.documents;"); part('the same documents, after a vacuum', f'call z_places.write_many($q${many}$q$);')
# what a save of the same document waits for
def beside(wait_before, wait_after, at):
    held = []; d = DOC(14); step = threading.Thread(target=lambda: held.append(psql(f"begin; select z_places.put_rows(1999999999, z_places.edit((select search from z_places.documents where artifact_id = {d}), 9)); select pg_sleep({wait_before}); update z_places.documents set words_no = 1999999999, words_version = number where artifact_id = {d}; select pg_sleep({wait_after}); rollback; select 'done';")))
    step.start(); time.sleep(at); t = time.time(); got = psql(f"set lock_timeout = '8s'; begin; update z_places.documents set search = z_places.edit(search, 8), number = number + 1 where artifact_id = {d}; rollback; select 'done';", True); took = time.time() - t; still = step.is_alive(); step.join()
    return got, took, still, held[0]
got, took, still, held = beside(4, 0, 2.5); ok = got == 'done' and still and held.endswith('done'); bad += [] if ok else ['beside']
print(f"BESIDE {F} | a save of the same document while the rows are written and the last step has not begun: {'done' if ok else 'NOT DONE ' + got + held} after {took * 1000:.0f} ms, the transaction still open: {still}", flush=True)
got, took, still, held = beside(0, 4, 2.5); ok = got == 'done' and not still or took > 1; bad += [] if ok else ['control']
print(f"CONTROL {F} | a save that comes after the last step and before the commit waits: {took * 1000:.0f} ms of the 4 s that the transaction stayed open after that step", flush=True)
print('PROVES NOTHING OR FAILED:' if bad else 'EVERY PART RAN', bad); sys.exit(2 if bad else 0)
