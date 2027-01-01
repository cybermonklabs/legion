-- 20270101164000_search_text_versions_autovacuum.up.sql
--
-- Autovacuum vacuums search_text_versions once 2 % of its rows are dead or new. The default is 20 %.
--
-- Why. The index search_text_versions_item_start can answer whether a text had a version by a past
-- time. PostgreSQL answers from the index alone only for rows on pages that vacuum has marked as
-- visible to everyone, and it reads the table for each other row. Each new version clears the mark of
-- its own page and of the page of the version that it ends. With the default, about half of the pages
-- of a table of 1.5 million rows had no mark.
--
-- The limit is a share and not a fixed number of rows, unlike that of issues
-- (20261221144802_issues_autovacuum). What a search pays follows the share of the pages without a
-- mark. And a vacuum that removes dead rows reads every index of the table whole, the large keyword
-- index among them, so with a fixed number a table that is written more often would pay for that more
-- often. A new version ends the one before it, so dead and new rows grow together and both shares are
-- the same.
--
-- Locks. Setting these parameters takes SHARE UPDATE EXCLUSIVE on the table. No read and no write of
-- its rows waits for that lock. The lock waits for a VACUUM, an ANALYZE, an index build or other DDL on
-- the table. The runner takes it first (pgmigrate.Exec), for at most pgmigrate.FirstLockTimeout, in which
-- PostgreSQL ends a routine autovacuum that is in the way. The limit below bounds the statement's own
-- wait where the runner's login cannot take that lock. After either limit the runner tries again.
set local lock_timeout = '500ms';

alter table public.search_text_versions
  set (autovacuum_vacuum_scale_factor = 0.02, autovacuum_vacuum_insert_scale_factor = 0.02);
