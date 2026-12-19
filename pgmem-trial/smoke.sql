-- The extensions Dispatch's migrations create, and one BM25 search through pg_textsearch's index,
-- on a pgmem server started with pg_textsearch preloaded.
select version();
show shared_preload_libraries;
show pg_textsearch.compress_segments;
select name, default_version from pg_available_extensions
  where name in ('vector', 'pg_textsearch', 'btree_gin', 'pg_stat_statements') order by name;
create extension if not exists vector;
create extension if not exists btree_gin;
create extension if not exists pg_textsearch;
select extname, extversion from pg_extension order by extname;
create table smoke_docs (id int primary key, body text not null);
insert into smoke_docs values
  (1, 'the outbox latency rose after the deploy'),
  (2, 'search ranks documents by BM25'),
  (3, 'the outbox drains once a minute');
create index smoke_docs_bm25 on smoke_docs using bm25 (body) with (text_config = 'english');
select id, body <@> to_bm25query('outbox latency', 'smoke_docs_bm25') as score
  from smoke_docs order by body <@> to_bm25query('outbox latency', 'smoke_docs_bm25') limit 3;
