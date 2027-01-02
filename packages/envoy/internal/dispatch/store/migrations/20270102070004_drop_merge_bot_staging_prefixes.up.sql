-- 20270102070004_drop_merge_bot_staging_prefixes.up.sql
--
-- merge_bot_stagings.members holds the leading parts of a built batch, which merge_bot_staging_prefixes holds too.
-- Nothing has written that table since 20270101032400.
--
-- It compares nothing. The changelog entry of its release has the query that does, to run before the upgrade.
--
-- The table points to merge_bot_stagings, so its drop takes ACCESS EXCLUSIVE on that table too, for a catalog-only change.
-- At each try the migration first waits 500 ms at most for merge_bot_stagings alone, and then does not wait for the table
-- that goes. So a read or write of a batch queues behind it for 500 ms at most, and the runner tries again where another
-- transaction holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table. The down file of 20270101032400 is of no use
-- after this: the trigger that it makes writes the table.
set local lock_timeout = '500ms';
lock table public.merge_bot_stagings in access exclusive mode;
lock table public.merge_bot_staging_prefixes in access exclusive mode nowait;
-- legion-envoy-v40.29.0 stopped using merge_bot_staging_prefixes.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_staging_prefixes;
