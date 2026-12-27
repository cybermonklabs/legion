-- 20261229100001_drop_delivery_copy_triggers.up.sql
--
-- Drops the triggers that copied a changed row to a table that 20261229100000 dropped. Their
-- functions have done nothing since then.
set local lock_timeout = '500ms';

drop trigger merge_bot_marks_mirror on public.merge_bot_marks;
drop trigger merge_bot_queue_reads_mirror on public.merge_bot_queue_reads;
drop trigger delivery_pull_requests_mirror on public.delivery_pull_requests;
drop function public.merge_bot_mirror_mark();
drop function public.merge_bot_mirror_queue_read();
drop function public.delivery_mirror_attribution();
