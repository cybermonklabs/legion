\pset pager off
select ready, paused, public.search_vectors_ready() as usable from public.search_vectors_fill;
select kind, count(*) as rows, count(*) filter (where embedding is null) as unrounded from public.search_vectors group by kind order by kind;
select pg_size_pretty(pg_relation_size('public.search_vectors')) as heap, pg_size_pretty(pg_total_relation_size('public.search_vectors')) as whole, pg_size_pretty(pg_total_relation_size('public.embeddings')) as embeddings;
