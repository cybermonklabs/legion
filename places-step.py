"""places-step.py <recorded searches, not read> <folder> db=<database> [edits=90] [every=2] [saves=300]: what the background step costs that writes the places of a new version, for the two layouts of places.sql.
A version has a number of its own. The step inserts the version's rows under a new number and then says, in the same transaction, that this number is the present one. The rows of replaced numbers go later, in batches.
It leaves the two layouts of its documents unlike each other, so it runs after every trial of a search."""
import os, re, statistics as S, subprocess, sys, threading, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); base = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DSN = U.urlunsplit(base._replace(path='/' + opt['db'])); bad = []
def psql(sql, may=False):
    r = subprocess.run(['psql', DSN, '-XqAt', '-F', '|', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True)
    if r.returncode and not may: print('PROVES NOTHING: a statement failed:', re.sub(r"'[^']{24,}'", "'…'", r.stderr)[:400]); sys.exit(2)
    return r.stdout.strip() if not r.returncode else 'REFUSED ' + r.stderr.strip()[:160]
psql(r"""
create or replace function z_places.at(positions smallint[], weights text[]) returns text language sql immutable parallel safe as $$ select case when positions is null then '' when 'D' = all(weights) then array_to_string(positions, ',')
  else (select string_agg(p.a::text || case p.w when 'D' then '' else p.w end, ',' order by p.n) from unnest(positions, weights) with ordinality p(a, w, n)) end $$;
create or replace function z_places.step(layout text, doc uuid, words tsvector, at timestamptz, out new_no int, out wrote int) language plpgsql as $$
declare was z_places.numbers; begin
  select * into was from z_places.numbers where artifact_id = doc and present;
  new_no := nextval('z_places.next_no');
  insert into z_places.numbers (no, artifact_id, version, project_key, issue_key, created_at, is_doc, present) values (new_no, doc, was.version + 1, was.project_key, was.issue_key, at, was.is_doc, false);
  if layout = 'W' then insert into z_places.words select lexeme, new_no, z_places.at(positions, weights) from unnest(words);
  else insert into z_places.parts select part, new_no, piece, string_agg(z_places.piece(word, places), ' ')::tsvector from (select (hashtext(lexeme) & 127)::smallint as part, lexeme as word, z_places.at(positions, weights) as places,
      (sum(octet_length(lexeme) + octet_length(z_places.at(positions, weights)) + 8) over (partition by hashtext(lexeme) & 127 order by lexeme collate "C") / 1200)::smallint as piece from unnest(words)) x group by part, piece;
  end if;
  get diagnostics wrote = row_count;
  update z_places.numbers set present = false where no = was.no; update z_places.numbers set present = true where no = new_no;
end $$;
create or replace function z_places.clean(layout text, old int, words tsvector) returns int language plpgsql as $$ declare n int; begin
  if layout = 'W' then delete from z_places.words w using unnest(words) u where w.word = u.lexeme collate "C" and w.no = old;
  else delete from z_places.parts where part = any(array(select generate_series(0, 127)::smallint)) and no = old; end if;
  get diagnostics n = row_count; delete from z_places.numbers where no = old and not present; return n; end $$;
create or replace function z_places.edited(t text, i int) returns tsvector language sql stable as $$ select public.search_vector('', public.search_document_text('a line put in near the top of the text by edit number ' || i || E'\n' || t)) $$;
create table if not exists z_places.settled (no int primary key, had int not null);
create or replace procedure z_places.settle(layout text, doc uuid) language plpgsql as $$ declare w record; begin select * into w from z_places.step(layout, doc, (select search from public.document_search where artifact_id = doc), now()); insert into z_places.settled values (w.new_no, w.wrote); commit; end $$;
create or replace procedure z_places.removed(what text, n bigint, had bigint) language plpgsql as $$ begin if n is distinct from had or had = 0 then raise exception 'REMOVAL % took away % rows, and the replaced versions had %', what, n, had; end if; end $$;
create or replace procedure z_places.write_one(name text, doc uuid, t text) language plpgsql as $$
declare layout text; pass int; words tsvector; old_words tsvector; was int; had int; w record; a pg_lsn; b timestamptz; n int; ms numeric; begin
  foreach layout in array array['W', 'K'] loop
    call z_places.settle(layout, doc); select search into old_words from public.document_search where artifact_id = doc; select z.had into had from z_places.settled z join z_places.numbers m using (no) where m.artifact_id = doc and m.present;
    for pass in 1 .. 3 loop
      b := clock_timestamp(); words := z_places.edited(t, pass); ms := extract(epoch from clock_timestamp() - b) * 1000; select no into was from z_places.numbers where artifact_id = doc and present; commit;
      if pass = 2 then checkpoint; end if;
      a := pg_current_wal_insert_lsn(); b := clock_timestamp(); select * into w from z_places.step(layout, doc, words, now()); commit;
      raise warning 'STEP % | % | % | words made in % ms | % rows | % kB of log | % ms', name, layout, case pass when 1 then 'first' when 2 then 'after a checkpoint' else 'again' end, round(ms), w.wrote, round(pg_wal_lsn_diff(pg_current_wal_insert_lsn(), a) / 1024), round(extract(epoch from clock_timestamp() - b) * 1000, 1);
      a := pg_current_wal_insert_lsn(); b := clock_timestamp(); n := z_places.clean(layout, was, old_words); commit;
      raise warning 'CLEANED % | % | % dead rows, all that the replaced version had | % kB of log | % ms', name, layout, n, round(pg_wal_lsn_diff(pg_current_wal_insert_lsn(), a) / 1024), round(extract(epoch from clock_timestamp() - b) * 1000, 1);
      call z_places.removed(name || ' ' || layout, n, had); had := w.wrote; old_words := words;
    end loop;
  end loop; end $$;
create or replace procedure z_places.edit_again(layout text, doc uuid, t text, times int, every numeric, batch int) language plpgsql as $$
declare i int; words tsvector; old_words tsvector; olds int[] := '{}'; vectors text[] := '{}'; was int; w record; b timestamptz; c timestamptz; took numeric[] := '{}'; cleaned numeric[] := '{}'; late int := 0; a pg_lsn; n bigint := 0; k int; gone bigint := 0; had bigint; begin
  call z_places.settle(layout, doc); select z.had into had from z_places.settled z join z_places.numbers m using (no) where m.artifact_id = doc and m.present; a := pg_current_wal_insert_lsn();
  select search into old_words from public.document_search where artifact_id = doc; c := clock_timestamp();
  for i in 1 .. times loop
    select no into was from z_places.numbers where artifact_id = doc and present; commit;
    b := clock_timestamp(); words := z_places.edited(t, i); select * into w from z_places.step(layout, doc, words, now()); commit; n := n + w.wrote;
    took := took || round(extract(epoch from clock_timestamp() - b) * 1000, 1); olds := olds || was; vectors := vectors || old_words::text; old_words := words;
    if cardinality(olds) >= batch or i = times then b := clock_timestamp(); for k in 1 .. cardinality(olds) loop gone := gone + z_places.clean(layout, olds[k], vectors[k]::tsvector); end loop; commit; cleaned := cleaned || round(extract(epoch from clock_timestamp() - b) * 1000, 1); olds := '{}'; vectors := '{}'; end if;
    if clock_timestamp() > c + i * every * interval '1 second' then late := late + 1; else perform pg_sleep(extract(epoch from c + i * every * interval '1 second' - clock_timestamp())); end if;
  end loop;
  call z_places.removed('of the document edited again and again ' || layout, gone, had + n - w.wrote);
  raise warning 'AGAIN % | % edits, one each % s | words and step: middle % ms, largest % | a batch of % cleaned: middle % ms, largest % | not done before the next was due % | % rows | % MB of log', layout, times, every,
    (select percentile_disc(.5) within group (order by x) from unnest(took) x), (select max(x) from unnest(took) x), batch, (select percentile_disc(.5) within group (order by x) from unnest(cleaned) x), (select max(x) from unnest(cleaned) x), late, n, round(pg_wal_lsn_diff(pg_current_wal_insert_lsn(), a) / 1048576);
end $$;
create or replace function z_places.large_doc(which int) returns uuid language sql stable as $$ select artifact_id from z_places.large_docs l where l.n = which $$;
create or replace function z_places.large_text(which int) returns text language sql stable as $$ select markdown from z_places.large_docs l where l.n = which $$;
create or replace procedure z_places.choose(saves int) language plpgsql as $$ begin
  drop table if exists z_places.chosen; create table z_places.chosen as select d.artifact_id, x.markdown, d.search, hashtext(d.artifact_id::text) & 1 as half, row_number() over (order by md5(d.artifact_id::text || 'many')) as o from (select * from public.document_search order by md5(artifact_id::text || 'many') limit saves * 30) d join public.artifact_versions x on x.artifact_id = d.artifact_id and x.number = d.number join z_places.numbers m on m.artifact_id = d.artifact_id and m.present and m.is_doc
    where octet_length(x.markdown) between 15000 and 25000; delete from z_places.chosen c using (select artifact_id, row_number() over (partition by half order by o) as n from z_places.chosen) r where r.artifact_id = c.artifact_id and r.n > saves; analyze z_places.chosen; end $$;
create or replace procedure z_places.settle_all(layout text) language plpgsql as $$ declare one record; begin for one in select artifact_id from z_places.chosen order by o loop call z_places.settle(layout, one.artifact_id); end loop; end $$;
create or replace procedure z_places.many(layout text, saves int, half int) language plpgsql as $$
declare one record; w record; a pg_lsn; b timestamptz; d timestamptz; had bigint; n bigint := 0; made numeric := 0; c timestamptz; words tsvector; olds int[] := '{}'; k int := 0; s numeric; lsn numeric; begin
  create temp table if not exists z_chosen as select c.artifact_id, c.markdown, c.search, 0 as was from z_places.chosen c where many.half is null or c.half = many.half order by c.o limit saves; analyze z_chosen; update z_chosen z set was = m.no from z_places.numbers m where m.artifact_id = z.artifact_id and m.present; commit;
  a := pg_current_wal_insert_lsn(); b := clock_timestamp();
  for one in select * from z_chosen loop c := clock_timestamp(); words := z_places.edited(one.markdown, 1); made := made + extract(epoch from clock_timestamp() - c) * 1000; select * into w from z_places.step(layout, one.artifact_id, words, now()); commit; n := n + w.wrote; k := k + 1; end loop;
  s := extract(epoch from clock_timestamp() - b); lsn := pg_wal_lsn_diff(pg_current_wal_insert_lsn(), a);
  raise warning 'RATE %, process % of them | % saves of different documents, % words on average | % a second with one process | each: % ms, of it % to make the words | % rows | % kB of log', layout, coalesce(half + 1, 1), k, (select round(avg(array_length(regexp_split_to_array(markdown, '\s+'), 1))) from z_chosen), round(k / s, 1), round(s * 1000 / k, 1), round(made / k, 1), round(n::numeric / k), round(lsn / k / 1024);
  a := pg_current_wal_insert_lsn(); b := clock_timestamp(); n := 0; for one in select * from z_chosen loop n := n + z_places.clean(layout, one.was, one.search); commit; end loop; d := clock_timestamp(); select sum(z.had) into had from z_places.settled z join z_chosen c on c.was = z.no; call z_places.removed('after the rate ' || layout, n, had);
  raise warning 'RATE %, process % | the removal of the old rows, all that they had: % ms, % rows and % kB of log each | WITH IT a save costs % ms, so one process holds % a second', layout, coalesce(half + 1, 1), round(extract(epoch from d - b) * 1000 / k, 1), round(n::numeric / k), round(pg_wal_lsn_diff(pg_current_wal_insert_lsn(), a) / k / 1024), round(s * 1000 / k + extract(epoch from d - b) * 1000 / k, 1), round(k / (s + extract(epoch from d - b)), 1);
end $$;
""")
def told(sql, limit=1800):
    r = subprocess.run(['psql', DSN, '-XqAt', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True, timeout=limit)
    for l in (r.stdout + r.stderr).split('\n'):
        if l.strip() and 'CONTEXT' not in l and 'NOTICE' not in l: print(re.sub(r'^psql:[^ ]* *', '', l).replace('WARNING:  ', '')[:400], flush=True)
    if r.returncode: bad.append(sql[:40])
size = lambda t: psql(f"select pg_table_size('z_places.{t}') || '|' || pg_indexes_size('z_places.{t}') || '|' || (select coalesce(n_dead_tup, 0) || '|' || autovacuum_count from pg_stat_all_tables where relid = 'z_places.{t}'::regclass)").split('|')
print('SETTINGS', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('full_page_writes', 'wal_compression', 'fsync', 'synchronous_commit', 'autovacuum', 'shared_buffers', 'debug_io_direct')"))
DOC = lambda n: f"z_places.large_doc({n})"; TEXT = lambda n: f"z_places.large_text({n})"
for n, name in ((15, 'of 200 words'), (14, 'of 12,000 words'), (1, 'of 1 MB')): told(f"call z_places.write_one('{name}', {DOC(n)}, {TEXT(n)});")
for layout, table in (('W', 'words'), ('K', 'parts')):
    told(f"vacuum z_places.{table};"); before = size(table)
    told(f"call z_places.edit_again('{layout}', {DOC(14)}, {TEXT(14)}, {int(opt.get('edits', 90))}, {float(opt.get('every', 2))}, 10);")
    time.sleep(2); after = size(table); print(f"AGAIN {layout} | its rows grew by {(int(after[0]) - int(before[0])) / 1048576:.1f} MB, its indexes by {(int(after[1]) - int(before[1])) / 1048576:.1f} MB | dead rows {before[2]} then {after[2]} | autovacuum came {int(after[3]) - int(before[3])} times", flush=True)
told(f"call z_places.choose({int(opt.get('saves', 300))});"); print('CHOSEN for the rate, in each half:', psql("select string_agg(n::text, ' and ') from (select count(*) n from z_places.chosen group by half) x"))
for layout in 'WK': told(f"call z_places.settle_all('{layout}'); checkpoint; call z_places.many('{layout}', {int(opt.get('saves', 300))}, null);")
print('TWO PROCESSES AT ONCE, each with documents of its own; the log of each line holds what both wrote:')
for layout in 'WK': told(f"call z_places.settle_all('{layout}'); checkpoint;"); T = [threading.Thread(target=told, args=(f"call z_places.many('{layout}', {int(opt.get('saves', 300))}, {half});",)) for half in (0, 1)]; [t.start() for t in T]; [t.join() for t in T]
for layout in 'WK':
    held = []; step = threading.Thread(target=lambda: held.append(psql(f"begin; select * from z_places.step('{layout}', {DOC(14)}, z_places.edited({TEXT(14)}, 5), now()); select pg_sleep(4); rollback;"))); step.start(); time.sleep(2)
    t = time.time(); got = psql(f"set lock_timeout = '1s'; begin; update public.artifacts set last_seq = last_seq + 1 where id = {DOC(14)}; update public.document_search set number = number where artifact_id = {DOC(14)}; insert into z_places.owed select artifact_id, 2, project_key, null, now(), true, 'x', 'x' from z_places.large_docs where n = 14 on conflict do nothing; rollback; select 'done';", True); took = time.time() - t
    still = step.is_alive(); step.join(); ok = got.endswith('done') and still and not held[0].startswith('REFUSED'); bad += [] if ok else ['beside']
    print(f"BESIDE {layout} | a save of the same document while the step's transaction is open: {'done' if ok else 'NOT DONE ' + got[:200] + held[0][:200]} after {took * 1000:.0f} ms, the step still open: {still}", flush=True)
print('CONTROL, a save that needs the row the step has changed waits:', end=' ')
held = []; step = threading.Thread(target=lambda: held.append(psql(f"begin; update public.document_search set number = number where artifact_id = {DOC(14)}; select pg_sleep(4); rollback;"))); step.start(); time.sleep(1.5); got = psql(f"set lock_timeout = '1s'; begin; update public.document_search set number = number where artifact_id = {DOC(14)}; rollback; select 'done';", True); step.join(); print('yes, ' + got[:80] if 'lock timeout' in got else 'NO: ' + got[:120])
if 'lock timeout' not in got: bad.append('control')
print('PROVES NOTHING OR FAILED:' if bad else 'EVERY PART RAN', bad); sys.exit(2 if bad else 0)
