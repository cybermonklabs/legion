-- 20261222150020_legion_engines_drop.up.sql — drop the tables of Dispatch's old Legion facts engine
-- and the trigger that copied the observation history into legion_current.
--
-- Dispatch's board, Delivery and Pipeline numbers come from the event store's views, and the
-- release before this one deleted the engines that wrote these tables: the Legion facts consumer
-- (issue_facts, issue_facts_cursor, issue_facts_computed and issue_filings). In that release the
-- Legion state intake also upserts legion_current itself, one row per field with the moment its
-- value changed (legion_current.changed_at, 20261222150000), and appends each row it moved to
-- legion_observations after that, for the history's last readers; so the trigger
-- legion_observations_current, which upserted legion_current from each insert (20261117022936,
-- 20261222150000), finds each such row already held and has nothing left to do. No statement of
-- the release before this one reads or writes the four facts tables, and that release is the
-- oldest one that may serve beside this migration during the roll (store README, "Rolling
-- releases").
--
-- Dropped, with every row they hold, their indexes and their triggers:
--   issue_facts            (20261117100000, 20261128041128) and its row trigger issue_facts_changed
--                          (20261117100002), which logged each write into delivery_changes_pending.
--                          The function is dropped after it.
--   issue_facts_cursor     (20261117100000)
--   issue_facts_computed   (20261117100003)
--   issue_filings          (20261117100007) and its row trigger issue_filings_changed
--                          (20261117100019). The function is dropped after it.
-- And the trigger legion_observations_current on legion_observations, then its function.
--
-- Kept: legion_observations itself. The intake still appends to it for its two readers, GET
-- /api/v{1,2}/projects/{key}/legion/observations and legion.ChildStartHistory; it is dropped once
-- both read another source and a release has stopped writing it. Kept too: delivery_changes_pending and its functions
-- delivery_change_log_pending and delivery_changes_drain (20261117100001). Their only writers were
-- the two triggers dropped here, so no row is added to the outbox from this migration on; the rows
-- it holds stay until a later change clears them.
-- delivery_changes keeps the kinds issue_facts and issue_filings in its check, since rows of those
-- kinds stay in the log until it is pruned.
--
-- Locks: each table drop takes ACCESS EXCLUSIVE on the table it drops, and the trigger drop takes
-- it on legion_observations for the catalog change alone, which holds off the observations route's
-- reads for that moment. issue_filings references projects (key) by foreign key, and dropping such
-- a table removes the key's triggers on projects, which takes ACCESS EXCLUSIVE on projects too
-- (measured on Postgres 18: the same lock a drop of the constraint alone takes), held to this
-- migration's commit. The drops read no row and rewrite nothing, so the locks are held for the
-- catalog changes alone, but each waits behind every read of its table in flight, within
-- pgmigrate.LockTimeout. Nothing is restored on a rollback: the release before this one reads none
-- of the dropped tables and writes legion_current itself. Each table drop says so to
-- Squawk beside it, and so does each function drop: no build from the release before calls them.
drop trigger legion_observations_current on legion_observations;
-- squawk-ignore ban-drop-function
drop function legion_observations_current();

drop trigger issue_facts_changed on issue_facts;
-- squawk-ignore ban-drop-function
drop function issue_facts_changed();
-- squawk-ignore ban-drop-table
drop table issue_facts;

drop trigger issue_filings_changed on issue_filings;
-- squawk-ignore ban-drop-function
drop function issue_filings_changed();
-- squawk-ignore ban-drop-table
drop table issue_filings;

-- squawk-ignore ban-drop-table
drop table issue_facts_cursor;
-- squawk-ignore ban-drop-table
drop table issue_facts_computed;
