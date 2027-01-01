-- 20270101041500_search_items_autovacuum.up.sql
--
-- PostgreSQL vacuums search_items once 2% of its rows are dead, and no longer waits for 20%. In December 2026
-- the table had 1.43 million rows and about 30,700 of them died a day, most of them old texts of edited
-- documents: the default waited about nine days, and this value waits about one.
--
-- Until a VACUUM has marked a dead row, a join of a bm25 index's segments keeps its text, and the index goes on
-- counting it in the number of texts and in their mean length, by which each text is ranked.
--
-- The table that holds the long values of search_items takes the setting over, since it has none of its own.
--
-- Locks. The statement takes SHARE UPDATE EXCLUSIVE on search_items, as the runner does before it. No search and
-- no save waits for that lock or holds it up. It waits for a VACUUM, an ANALYZE, an index build or other DDL of the
-- table, and they wait for it. It changes the table's row in pg_class alone.
set local lock_timeout = '500ms';

alter table public.search_items set (autovacuum_vacuum_scale_factor = 0.02);
