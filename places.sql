-- places.sql: the places of each word of each document, for every document of this copy, in two layouts:
--   z_places.words   one row for each word and document. The index (word, no) holds the places too, so a search reads a stretch of that index and no row
--   z_places.parts   each document's words in 128 parts by a hash of the word. The index (part, no, piece) holds the part too. A search reads the parts of its words,
--                    of every document; a save writes at most 128 rows and not one for each word
-- Both name a document by a short number. z_places.numbers holds for it what a search asks before it ranks: the document's id, project, issue and time.
-- The number stands for one version of a document: a new version gets rows of its own, and "present" says which number a search takes. z_places.owed names the documents whose words
-- have no rows yet, with their text; z_places.missing holds small documents, 3 MB together, and the large ones, to be put there.
-- It writes the schema z_places, and ten documents of 1 MB one each of 0.3 and 3 MB one of 12,000 words, one of 200 and up to 400 of ordinary size with their true words in the project with the most documents, which places-end.sql takes out again.
\set ON_ERROR_STOP on
\timing on
create schema if not exists z_places;
drop table if exists z_places.raw, z_places.large, z_places.words, z_places.parts, z_places.packed, z_places.numbers, z_places.owed, z_places.missing, z_places.large_docs, z_places.settled, z_places.chosen;
drop sequence if exists z_places.next_no;
set session_replication_role = replica;
delete from public.document_search where artifact_id in (select id from public.artifacts where slug like 'z-large-%');
delete from public.artifacts where slug like 'z-large-%';
create table z_places.large_docs as
  with pool as materialized (select d.artifact_id, x.markdown from (select artifact_id, number from public.document_search order by md5(artifact_id::text) limit 2000) d join public.artifact_versions x using (artifact_id, number) where octet_length(x.markdown) between 5000 and 60000),
       most as (select project_key from public.artifacts where kind = 'doc' and project_key is not null group by 1 order by count(*) desc limit 1)
  select i as n, md5('z-large-' || i)::uuid as artifact_id, (select project_key from most) as project_key, timestamptz '2026-07-01' as created_at,
         (select left(case when i in (1, 2, 12) then repeat('lantern harbour ', 300) || E'\n\n' else '' end || string_agg(markdown, E'\n\n' order by o), case i when 11 then 314573 when 12 then 3145728 else 1048576 end) from (select markdown, md5(artifact_id::text || i) as o from pool order by o limit 320) t) as markdown from generate_series(1, 12) i;
insert into z_places.large_docs select 14, md5('z-large-14')::uuid, project_key, created_at, array_to_string((regexp_split_to_array(markdown, '\s+'))[1:12000], ' ') from z_places.large_docs where n = 3;
insert into z_places.large_docs select 15, md5('z-large-15')::uuid, project_key, created_at, array_to_string((regexp_split_to_array(markdown, '\s+'))[1:200], ' ') from z_places.large_docs where n = 4;
insert into z_places.large_docs select 100 + o, md5('z-large-small-' || o)::uuid, (select min(project_key) from z_places.large_docs), timestamptz '2026-07-01', markdown from (select x.markdown, row_number() over (order by md5(d.artifact_id::text || 'small')) as o from (select artifact_id, number from public.document_search where artifact_id not in (select artifact_id from z_places.large_docs) order by md5(artifact_id::text || 'small') limit 1200) d join public.artifact_versions x using (artifact_id, number) where octet_length(x.markdown) between 1000 and 100000) t where o <= 400;
insert into public.artifacts (id, slug, name, kind, created_by, created_at, project_key, ref_key) select artifact_id, 'z-large-' || n, 'z large ' || n, 'doc', '{"id": "tester", "kind": "session"}', created_at, project_key, 'project/' || project_key || '/z-large-' || n from z_places.large_docs;
insert into public.document_search (artifact_id, number, created_at, search, project_key) select artifact_id, 1, created_at, public.search_vector('', public.search_document_text(markdown)), project_key from z_places.large_docs;
set session_replication_role = origin;
select 'LARGE DOCUMENTS, bytes of text, different words, words with 255 places, words first seen at the last place:', octet_length(l.markdown), length(d.search), (select count(*) from unnest(d.search) u where array_length(u.positions, 1) = 255), (select count(*) from unnest(d.search) u where u.positions[1] = 16383) from z_places.large_docs l join public.document_search d using (artifact_id) where n < 100 order by n;
set max_parallel_workers_per_gather = 8;
set parallel_setup_cost = 0;
set parallel_tuple_cost = 0;
set min_parallel_table_scan_size = 0;
set maintenance_work_mem = '4GB';
set work_mem = '1GB';
set max_parallel_maintenance_workers = 8;
select 'AT the numbers', clock_timestamp()::timestamptz(0);
create table z_places.numbers as select (row_number() over (order by d.artifact_id))::int as no, d.artifact_id, d.number as version, a.project_key, a.issue_key, d.created_at, a.kind = 'doc' as is_doc, true as present from public.document_search d join public.artifacts a on a.id = d.artifact_id;
alter table z_places.numbers add primary key (no);
create unique index one_present on z_places.numbers (artifact_id) where present;
create index on z_places.numbers (artifact_id, version);
create sequence z_places.next_no;
select setval('z_places.next_no', (select max(no) from z_places.numbers)) is not null as numbered;
create table z_places.owed (artifact_id uuid primary key, version int not null, project_key text, issue_key text, created_at timestamptz not null, is_doc boolean not null, markdown text not null, search tsvector not null);
create table z_places.missing as select l.n, l.artifact_id, 1 as version, l.project_key, null::text as issue_key, l.created_at, true as is_doc, l.markdown, d.search, sum(octet_length(l.markdown)) over (order by l.n) as bytes_so_far, false as large from z_places.large_docs l join public.document_search d using (artifact_id) where l.n > 100;
delete from z_places.missing where bytes_so_far > 3145728;
insert into z_places.missing select 100000 + l.n, l.artifact_id, 1, l.project_key, null, l.created_at, true, l.markdown, d.search, 0, true from z_places.large_docs l join public.document_search d using (artifact_id) where l.n < 100;
select 'DOCUMENTS THAT CAN BE OWED: small', count(*) filter (where not large), 'bytes', max(bytes_so_far), 'large', count(*) filter (where large) from z_places.missing;
vacuum (analyze) z_places.numbers;
select 'AT the pairs of document and word, for both layouts', clock_timestamp()::timestamptz(0);
create unlogged table z_places.raw as
  select u.lexeme collate "C" as word, n.no, (hashtext(u.lexeme) & 127)::smallint as part, coalesce((select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions, u.weights) with ordinality p(at, weight, n)), '') as places
    from public.document_search d join z_places.numbers n using (artifact_id) cross join lateral unnest(d.search) u;
analyze z_places.raw;
select 'AT the table of words', clock_timestamp()::timestamptz(0);
create table z_places.words as select word, no, places from z_places.raw order by word, no;
create or replace function z_places.piece(word text, places text) returns text language sql immutable parallel safe as $$ select '''' || replace(replace(word, '\', '\\'), '''', '''''') || '''' || case when places = '' then '' else ':' || places end $$;
select 'AT the table of parts', clock_timestamp()::timestamptz(0);
create unlogged table z_places.large as select part, no from z_places.raw group by part, no having sum(octet_length(word) + octet_length(places) + 8) > 1800;
create table z_places.parts as
  select part, no, 0::smallint as piece, string_agg(z_places.piece(word, places), ' ')::tsvector as search from z_places.raw r where not exists (select from z_places.large l where l.part = r.part and l.no = r.no) group by part, no order by part, no;
insert into z_places.parts
  select part, no, piece, string_agg(z_places.piece(word, places), ' ')::tsvector from (select r.part, r.no, r.word, r.places, (sum(octet_length(r.word) + octet_length(r.places) + 8) over (partition by r.part, r.no order by r.word) / 1200)::smallint as piece from z_places.raw r join z_places.large l on l.part = r.part and l.no = r.no) x group by part, no, piece;
select 'DOCUMENT PARTS in more than one piece:', count(*) from z_places.large;
drop table z_places.raw, z_places.large;
alter table z_places.words alter word set not null, alter no set not null, alter places set not null;
alter table z_places.parts alter part set not null, alter no set not null, alter piece set not null, alter search set not null;
select 'AT the index of words', clock_timestamp()::timestamptz(0);
create unique index words_by_word on z_places.words (word, no) include (places);
select 'AT the index of parts', clock_timestamp()::timestamptz(0);
create unique index parts_by_part on z_places.parts (part, no, piece) include (search);
select 'AT the vacuums', clock_timestamp()::timestamptz(0);
vacuum (analyze) z_places.words;
vacuum (analyze) z_places.parts;
select 'AT all made', clock_timestamp()::timestamptz(0);
select 'PLACES of ' || (select count(*) from public.document_search) || ' documents:', c.relname, c.reltuples::bigint as rows, pg_size_pretty(pg_table_size(c.oid)) as its_rows, (select string_agg(i.relname || ' ' || pg_size_pretty(pg_relation_size(i.oid)), ', ' order by i.relname) from pg_index x join pg_class i on i.oid = x.indexrelid where x.indrelid = c.oid) as indexes from pg_class c where c.relnamespace = 'z_places'::regnamespace and c.relkind = 'r' and c.relname in ('numbers', 'words', 'parts') order by 2;
select 'TODAY', pg_size_pretty(pg_table_size('public.document_search')) as rows_and_words, pg_size_pretty(pg_relation_size('public.document_search_vector')) as word_index;
