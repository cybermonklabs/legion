-- 20270102070002_merge_bot_queue_reads_copy_ends.up.sql
--
-- A write of merge_bot_queue_reads is copied no more to merge_window_queues.
-- 20270102070003 drops it. This file comes first and alone, because a migration that stops the reads of a busy table
-- drops beside it only tables that point to it.
--
-- The drop of a trigger takes ACCESS EXCLUSIVE, for a catalog-only change. A read or write of the table queues behind it for
-- 500 ms at most, and the runner tries again where another transaction holds the table.
--
-- No .down.sql: no release at or above the rollback floor reads the copies.
set local lock_timeout = '500ms';
drop trigger merge_bot_queue_reads_mirror on public.merge_bot_queue_reads;
-- squawk-ignore ban-drop-function
drop function public.merge_bot_mirror_queue_read();
