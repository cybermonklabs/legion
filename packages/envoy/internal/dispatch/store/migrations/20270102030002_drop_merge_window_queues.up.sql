-- 20270102030002_drop_merge_window_queues.up.sql
--
-- The newest read with entries in merge_bot_queue_reads is a repository's merge queue, which merge_window_queues holds
-- too: 20261229080701 copied its rows, and its triggers copied each later write. This ends the copying and drops the table.
--
-- It compares nothing. The changelog entry of its release has the query that does, to run before the upgrade.
--
-- The drop of the trigger takes ACCESS EXCLUSIVE on merge_bot_queue_reads, for a catalog-only change. At each try the
-- migration first waits 500 ms at most for that table alone, and then does not wait for the table that goes. So a read or
-- write of a queue queues behind it for 500 ms at most, and the runner tries again where another transaction holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.merge_bot_queue_reads in access exclusive mode;
lock table public.merge_window_queues in access exclusive mode nowait;
drop trigger merge_bot_queue_reads_mirror on public.merge_bot_queue_reads;
-- legion-envoy-v76.1.0 stopped using merge_window_queues.
-- squawk-ignore ban-drop-table
drop table public.merge_window_queues;
-- squawk-ignore ban-drop-function
drop function public.merge_bot_mirror_queue_read();
-- squawk-ignore ban-drop-function
drop function public.merge_window_mirror_queue();
-- squawk-ignore ban-drop-function
drop function public.merge_window_queue_groups(jsonb);
