-- 20261229100001_drop_delivery_copy_triggers.up.sql
--
-- Drops the triggers that copied a changed row to a table that 20261229100000 dropped. Their
-- functions have done nothing since then. It takes its three locks at once and waits for none:
-- where a table is held, the runner starts it again.
set local lock_timeout = '500ms';

lock table public.merge_bot_marks, public.merge_bot_queue_reads, public.delivery_pull_requests
    in access exclusive mode nowait;

drop trigger merge_bot_marks_mirror on public.merge_bot_marks;
drop trigger merge_bot_queue_reads_mirror on public.merge_bot_queue_reads;
drop trigger delivery_pull_requests_mirror on public.delivery_pull_requests;
drop function public.merge_bot_mirror_mark();
drop function public.merge_bot_mirror_queue_read();
drop function public.delivery_mirror_attribution();
