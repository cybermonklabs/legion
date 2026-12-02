-- 20261202100002_text_trees_retired_drop.up.sql
-- No build reads text_trees_retired, so waiting for a lock on its TOAST relation blocks no read
-- or write. Postgres cancels a routine autovacuum holding it after deadlock_timeout. The drop
-- frees the relation's files for other tables at once without writing WAL for row deletes;
-- Cloud SQL's disk itself does not shrink.
--
-- Postgres never cancels an anti-wraparound autovacuum for a lock. If one holds the retired
-- TOAST relation through all the runner's attempts, boot fails until that vacuum ends.
set local lock_timeout = '60s';
drop table text_trees_retired;
