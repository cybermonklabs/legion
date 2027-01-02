-- Rollback of 20270102200200_verification_owe_group_merge_window_queues: a read of the merge queue
-- no longer asks for a binding or marks a merge group. Run it only with no process of that release
-- serving. Each drop takes ACCESS EXCLUSIVE on merge_window_queues until the transaction ends.
drop trigger if exists verification_owe_group_merge_window_queues_insert on public.merge_window_queues;
drop trigger if exists verification_owe_group_merge_window_queues_update on public.merge_window_queues;
drop function if exists public.verification_owe_group_on_merge_window_queues();
