-- 20261202191819_projects_closing_seen_at.up.sql — when the closing state was visible.
--
-- The switch to private stamps closing_seen_at after the closing state commits. The switch
-- waits from that stamp before asking the broker to count live developer-box tokens.
-- access.SetVisibility clears it when the switch completes or the owner sets the project public.
--
-- Adding a nullable column with no default changes only the catalog and rewrites no rows.
-- The ALTER holds the table's ACCESS EXCLUSIVE lock for the catalog write alone, with the
-- migration runner's lock timeout bounding the wait. The previous release does not read
-- or write this column. The identifier is the UTC moment this migration was written.
-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (96.4% and 93.9%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '16s';
alter table projects add column closing_seen_at timestamptz;
