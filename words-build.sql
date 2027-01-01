-- words-build.sql: the last form of W for every document of this copy, in tables of its own.
--   z_places.documents        today's document_search with two more columns: words_no, the number of the document's rows, and words_version, the version that they belong to
--   z_places.document_words   one row for each word of a document, with at most 64 places; a word with more places has several rows. The index (word, no) holds the places too
-- The rows lie document by document, as a fill writes them. It gives the time and the log of each part.
-- First it puts in one document with a word of 2,046 bytes that has 255 places.
\set ON_ERROR_STOP on
set session_replication_role = replica;
delete from public.document_search where artifact_id = md5('z-large-16')::uuid;
delete from public.artifacts where id = md5('z-large-16')::uuid;
insert into public.artifacts (id, slug, name, kind, created_by, created_at, project_key, ref_key) select md5('z-large-16')::uuid, 'z-large-16', 'z large 16', 'doc', created_by, created_at, project_key, 'project/' || project_key || '/z-large-16' from public.artifacts where slug = 'z-large-15';
insert into public.document_search (artifact_id, number, created_at, search, project_key) select id, 1, created_at, (select ('''' || repeat('zqxw', 511) || 'zq'':' || string_agg(i::text, ',') || ' ''lantern'':300')::tsvector from generate_series(1, 255) i), project_key from public.artifacts where slug = 'z-large-16';
update public.document_search d set project_key = a.project_key from public.artifacts a where a.id = d.artifact_id and a.slug like 'z-large-%' and d.project_key is distinct from a.project_key;
set session_replication_role = origin;
select 'DOCUMENTS IN ALL', count(*), 'whose words name no project', count(*) filter (where d.project_key is null), 'where the document names another or one all the same', count(*) filter (where d.project_key is distinct from a.project_key) from public.document_search d join public.artifacts a on a.id = d.artifact_id;
select 'THE LONG WORD: bytes', octet_length(u.lexeme), 'places', array_length(u.positions, 1) from public.document_search d cross join lateral unnest(d.search) u where d.artifact_id = md5('z-large-16')::uuid order by 2 desc limit 1;
drop table if exists z_places.documents, z_places.document_words, z_places.built;
create table z_places.built (o int generated always as identity, what text, at timestamptz default clock_timestamp(), lsn pg_lsn default pg_current_wal_insert_lsn());
checkpoint;
insert into z_places.built (what) values ('begin');
create table z_places.documents (like public.document_search including defaults including storage including generated);
alter table z_places.documents add column words_no int, add column words_version int;
set work_mem = '1GB';
insert into z_places.documents select d.*, n.no, d.number from public.document_search d join (select artifact_id, (row_number() over (order by artifact_id))::int as no from public.document_search) n using (artifact_id);
insert into z_places.built (what) values ('the documents with their numbers');
set maintenance_work_mem = '4GB';
set max_parallel_maintenance_workers = 8;
alter table z_places.documents add primary key (artifact_id);
create index documents_words on z_places.documents using gin (search);
analyze z_places.documents;
insert into z_places.built (what) values ('the key and today''s word index of the documents');
set max_parallel_workers_per_gather = 8;
set parallel_setup_cost = 0;
set parallel_tuple_cost = 0;
set min_parallel_table_scan_size = 0;
create table z_places.document_words as
  select u.lexeme collate "C" as word, d.words_no as no,
         case when u.positions is null then '' when 'D' = all (u.weights) then array_to_string(u.positions[s:s + 63], ',')
              else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions[s:s + 63], u.weights[s:s + 63]) with ordinality p(at, weight, n)) end as places
    from z_places.documents d cross join lateral unnest(d.search) u cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) s;
alter table z_places.document_words alter word set not null, alter no set not null, alter places set not null;
insert into z_places.built (what) values ('the rows of words');
create index document_words_by_word on z_places.document_words (word, no) include (places);
insert into z_places.built (what) values ('the index (word, no) with the places');
vacuum (analyze) z_places.document_words;
vacuum (analyze) z_places.documents;
insert into z_places.built (what) values ('the vacuums');
drop sequence if exists z_places.next_words_no;
create sequence z_places.next_words_no;
select setval('z_places.next_words_no', (select max(words_no) from z_places.documents)) is not null as numbered;
select 'BUILT', what, round(extract(epoch from at - lag(at) over (order by o)), 1) as seconds, pg_size_pretty(pg_wal_lsn_diff(lsn, lag(lsn) over (order by o))) as log from z_places.built order by o;
select 'SIZES', c.relname, c.reltuples::bigint as rows, pg_relation_size(c.oid) / 8192 as pages, pg_size_pretty(pg_table_size(c.oid)) as with_outside, (select string_agg(i.relname || ' ' || pg_size_pretty(pg_relation_size(i.oid)), ', ') from pg_index x join pg_class i on i.oid = x.indexrelid where x.indrelid = c.oid) as indexes from pg_class c where c.oid in ('z_places.documents'::regclass, 'z_places.document_words'::regclass, 'public.document_search'::regclass);
select 'A DOCUMENT LIES ON', round(avg(pages)) as pages, 'its rows', round(avg(rows)) from (select count(distinct (ctid::text::point)[0]) as pages, count(*) as rows from z_places.document_words where no in (select words_no from z_places.documents order by md5(artifact_id::text) limit 20) group by no) x;
select 'WORDS OF MORE THAN ONE ROW', count(*) from (select 1 from z_places.document_words where no <= 2000 group by word, no having count(*) > 1) x;
