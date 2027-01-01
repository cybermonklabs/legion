-- 20270101164000_search_text_versions_autovacuum.up.sql
--
-- Autovacuum vacuums search_text_versions once its dead rows pass 50 plus 2 % of its rows, or its new rows
-- pass 1,000 plus 2 % of its rows times the share of its pages that are not frozen. The default of both
-- shares is 20 %.
--
-- Why. The index search_text_versions_item_start can answer whether a text had a version by a past
-- time. PostgreSQL answers from the index alone only for rows on pages that vacuum has marked as
-- visible to everyone, and it reads the table for each other row. Each new version clears the mark of
-- its own page and of the page of the version that it ends. With the default, about half of the pages
-- of a table of 1.5 million rows had no mark.
--
-- Both shares are set, because the new rows can be the only ones that count: the write of an end leaves
-- a dead row, but a read of its page can remove that row before a vacuum comes.
--
-- The limit is a share and not a fixed number of rows, unlike that of issues
-- (20261221144802_issues_autovacuum), because every vacuum of this table reads its whole keyword index.
-- The limit and that index grow together with the table. With a fixed number, a larger table that is
-- written more often would have a larger index read more often. The limit for new rows falls towards
-- 1,000 as more of the table is frozen. At 30,600 new versions a day that makes from about one to about
-- 30 vacuums a day, and no read and no write of a row waits for one.
--
-- Locks. Setting these parameters takes SHARE UPDATE EXCLUSIVE on the table. No read and no write of
-- its rows waits for that lock. The lock waits for a VACUUM, an ANALYZE, an index build or other DDL on
-- the table. The runner takes it first (pgmigrate.Exec), for at most pgmigrate.FirstLockTimeout, in which
-- PostgreSQL ends a routine autovacuum that is in the way. The limit below bounds the statement's own
-- wait where the runner's login cannot take that lock. After either limit the runner tries again.
set local lock_timeout = '500ms';

alter table public.search_text_versions
  set (autovacuum_vacuum_scale_factor = 0.02, autovacuum_vacuum_insert_scale_factor = 0.02);
