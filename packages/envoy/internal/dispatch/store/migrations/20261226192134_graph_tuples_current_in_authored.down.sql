-- pgmigrate:non-transactional
drop index concurrently if exists public.graph_tuples_current_in_authored;
