-- places-save.sql: what one save of a document writes: today's row with its word index and triggers, and the two layouts of z_places. For the document of middle size and
-- one of 12,000 words and one of 1 MB, and for two edits: 12 words put in at the beginning, which moves all places behind them, and 12 words put in at the end, which moves none.
-- Each save runs two times: the first after a checkpoint, when PostgreSQL logs each page whole once. Each save is rolled back.
\set ON_ERROR_STOP on
create or replace function z_places.moved(t text, by int) returns text language sql immutable as $$ select string_agg(least(16383, substring(x from '^\d+')::int + by)::text || substring(x from '[A-D]?$'), ',' order by n) from unnest(string_to_array(t, ',')) with ordinality u(x, n) $$;
create or replace procedure z_places.save(which text, doc uuid) language plpgsql as $$
declare edit text; way text; pass int; a pg_lsn; n bigint; n2 bigint; t timestamptz; v_no int; old tsvector; fresh tsvector; last_place int;
begin
  select m.no into v_no from z_places.numbers m where artifact_id = doc and present; select search into old from public.document_search where artifact_id = doc;
  select max(x) into last_place from unnest(old) u, unnest(u.positions) x;
  foreach edit in array array['at the beginning', 'at the end'] loop
    create temp table if not exists z_new (word text collate "C", part smallint, places text, change text) on commit preserve rows; truncate z_new;
    insert into z_new select lexeme, hashtext(lexeme) & 127, coalesce((select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions, u.weights) with ordinality p(at, weight, n)), ''), 'same' from unnest(old) u;
    if edit = 'at the beginning' then update z_new set places = z_places.moved(places, 12), change = 'moved' where places <> ''; end if;
    update z_new set places = case when edit = 'at the beginning' then (x.k)::text || ',' || places else places || ',' || least(16383, last_place + x.k)::text end, change = 'moved' from (select word as w, row_number() over (order by md5(word)) as k from z_new where places <> '' and places not like '%,%' limit 10) x where word = x.w;
    insert into z_new select w, hashtext(w) & 127, case when edit = 'at the beginning' then '11' else least(16383, last_place + 11)::text end, 'new' from unnest(array['zznewwordone', 'zznewwordtwo']) w;
    select string_agg(z_places.piece(word, places), ' ')::tsvector into fresh from z_new; analyze z_new; commit;
    foreach way in array array['today', 'words', 'parts'] loop
      for pass in 1 .. 2 loop
        if pass = 1 then checkpoint; end if;
        a := pg_current_wal_insert_lsn(); t := clock_timestamp();
        if way = 'today' then update public.document_search set search = fresh where artifact_id = doc; get diagnostics n = row_count;
        elsif way = 'words' then
          update z_places.words w set places = z.places from z_new z where z.change = 'moved' and w.word = z.word and w.no = v_no; get diagnostics n = row_count;
          insert into z_places.words select word, v_no, places from z_new where change = 'new'; get diagnostics n2 = row_count; n := n + n2;
        else
          delete from z_places.parts p where p.no = v_no and p.part in (select part from z_new where change <> 'same');
          insert into z_places.parts select part, v_no, piece, string_agg(z_places.piece(word, places), ' ')::tsvector from (select z.part, z.word, z.places, (sum(octet_length(word) + octet_length(places) + 8) over (partition by part order by word) / 1200)::smallint as piece from z_new z where part in (select part from z_new where change <> 'same')) x group by part, piece; get diagnostics n = row_count;
        end if;
        raise warning 'SAVE % document, % words, 12 words put in %: % | % | % rows | % kB of log | % ms', which, length(fresh), edit, way, case pass when 1 then 'after a checkpoint' else 'again' end, n, round(pg_wal_lsn_diff(pg_current_wal_insert_lsn(), a) / 1024), round((extract(epoch from clock_timestamp() - t) * 1000)::numeric, 1);
        rollback;
      end loop;
    end loop;
  end loop;
end $$;
select artifact_id as middle from (select artifact_id, percent_rank() over (order by pg_column_size(search)) p from public.document_search) x where p >= .5 order by p, artifact_id limit 1 \gset
select artifact_id as largest from z_places.large_docs where n = 1 \gset
select artifact_id as twelve from z_places.large_docs where n = 14 \gset
select 'SETTINGS of the log: ' || string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('full_page_writes', 'wal_compression', 'fsync', 'synchronous_commit', 'wal_level');
select 'DOCUMENTS TO SAVE, bytes of their words today: middle', (select pg_column_size(search) from public.document_search where artifact_id = :'middle'), 'largest', (select pg_column_size(search) from public.document_search where artifact_id = :'largest');
call z_places.save('middle', :'middle');
call z_places.save('12,000-word', :'twelve');
call z_places.save('1 MB', :'largest');
