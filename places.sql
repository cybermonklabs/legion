-- places.sql: the places of each word of each document, for every document of this copy, in two layouts:
--   z_places.words   one row for each word and document. The index (word, no) holds the places too, so a search reads a stretch of that index and no row
--   z_places.parts   each document's words in 128 parts by a hash of the word. The index (part, no, piece) holds the part too. A search reads the parts of its words,
--                    of every document; a save writes at most 128 rows and not one for each word
-- Both name a document by a short number. z_places.numbers holds for it what a search asks before it ranks: the document's id, project, issue and time.
-- It writes the schema z_places and nothing else.
\set ON_ERROR_STOP on
\timing on
create schema if not exists z_places;
drop table if exists z_places.raw, z_places.large, z_places.words, z_places.parts, z_places.packed, z_places.numbers;
set max_parallel_workers_per_gather = 8;
set parallel_setup_cost = 0;
set parallel_tuple_cost = 0;
set min_parallel_table_scan_size = 0;
set maintenance_work_mem = '4GB';
set work_mem = '1GB';
set max_parallel_maintenance_workers = 8;
create table z_places.numbers as select (row_number() over (order by d.artifact_id))::int as no, d.artifact_id, a.project_key, a.issue_key, d.created_at, a.kind = 'doc' as is_doc from public.document_search d join public.artifacts a on a.id = d.artifact_id;
alter table z_places.numbers add primary key (no);
create unique index on z_places.numbers (artifact_id);
vacuum (analyze) z_places.numbers;
create unlogged table z_places.raw as
  select u.lexeme collate "C" as word, n.no, (hashtext(u.lexeme) & 127)::smallint as part, coalesce((select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions, u.weights) with ordinality p(at, weight, n)), '') as places
    from public.document_search d join z_places.numbers n using (artifact_id) cross join lateral unnest(d.search) u;
analyze z_places.raw;
create table z_places.words as select word, no, places from z_places.raw order by word, no;
create or replace function z_places.piece(word text, places text) returns text language sql immutable parallel safe as $$ select '''' || replace(replace(word, '\', '\\'), '''', '''''') || '''' || case when places = '' then '' else ':' || places end $$;
create unlogged table z_places.large as select part, no from z_places.raw group by part, no having sum(octet_length(word) + octet_length(places) + 8) > 1800;
create table z_places.parts as
  select part, no, 0::smallint as piece, string_agg(z_places.piece(word, places), ' ')::tsvector as search from z_places.raw r where not exists (select from z_places.large l where l.part = r.part and l.no = r.no) group by part, no order by part, no;
insert into z_places.parts
  select part, no, piece, string_agg(z_places.piece(word, places), ' ')::tsvector from (select r.part, r.no, r.word, r.places, (sum(octet_length(r.word) + octet_length(r.places) + 8) over (partition by r.part, r.no order by r.word) / 1200)::smallint as piece from z_places.raw r join z_places.large l on l.part = r.part and l.no = r.no) x group by part, no, piece;
select 'DOCUMENT PARTS in more than one piece:', count(*) from z_places.large;
drop table z_places.raw, z_places.large;
alter table z_places.words alter word set not null, alter no set not null, alter places set not null;
alter table z_places.parts alter part set not null, alter no set not null, alter piece set not null, alter search set not null;
create unique index words_by_word on z_places.words (word, no) include (places);
create unique index parts_by_part on z_places.parts (part, no, piece) include (search);
vacuum (analyze) z_places.words;
vacuum (analyze) z_places.parts;
select 'PLACES of ' || (select count(*) from public.document_search) || ' documents:', c.relname, c.reltuples::bigint as rows, pg_size_pretty(pg_table_size(c.oid)) as its_rows, (select string_agg(i.relname || ' ' || pg_size_pretty(pg_relation_size(i.oid)), ', ' order by i.relname) from pg_index x join pg_class i on i.oid = x.indexrelid where x.indrelid = c.oid) as indexes from pg_class c where c.relnamespace = 'z_places'::regnamespace and c.relkind = 'r' order by 2;
select 'TODAY', pg_size_pretty(pg_table_size('public.document_search')) as rows_and_words, pg_size_pretty(pg_relation_size('public.document_search_vector')) as word_index;
