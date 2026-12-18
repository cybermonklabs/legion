-- 20261218151056_search_condition_words.up.sql
--
-- search_condition_words(condition, most) answers the kind and ctid of the first `most` rows of
-- search_items that meet `condition`, a tsquery of a condition's words: the scan of a condition's
-- words that the BM25 read's condition-first gate counts (api.searchBM25ConditionCandidates). It is
-- a function, not a scan in the read's text, for its settings:
--
-- - The read turns sequential and bitmap scans off (api.searchBM25PlanSettings), so both count one
--   disabled plan node there and the planner chose between them by cost. Where many rows hold the
--   words, it chose the sequential scan, which tests each row's stored vector: on production on
--   2026-12-18 that took 0.80 s to count 50,001 rows. Here sequential scans are off and bitmap scans
--   on, so the scan reads the GIN index search_items_search.
-- - work_mem 16MB keeps the bitmap exact. At the server's 4 MB, a bitmap of a condition whose words
--   many rows hold went lossy and the recheck tested each row's stored vector anyway (0.72 s to
--   count 50,001 rows); at 16 MB the same count took 86-109 ms. A TID bitmap holds about 64 bytes
--   a heap page exactly, so 16 MB holds about 262,000 pages, and search_items had 155,902.
--
-- PostgreSQL never inlines a function that sets a setting: it plans the function's statement on
-- its own under these settings, and restores each when the function returns, so no other statement
-- of the read, and no later statement of the search, runs under them. search_path is pg_catalog,
-- and the table is named with its schema, so no object of another schema stands in for either.
--
-- `create function` takes no lock on search_items and changes no row, and no build that serves
-- while a release rolls calls it but the one that ships with it.
create function public.search_condition_words(condition tsquery, most integer)
returns table (kind text, item tid)
language sql stable
set enable_seqscan = off
set enable_bitmapscan = on
set work_mem = '16MB'
set search_path = pg_catalog
as $$ select s.kind, s.ctid from public.search_items s where s.search @@ $1 limit $2 $$;
