-- Rollback of 20270102200100_verification_owe_group_merge_window_merge_groups: a recorded or ended
-- merge group no longer marks or ends its Dispatch verification. Run it only with no process of that
-- release serving. Each drop takes ACCESS EXCLUSIVE on merge_window_merge_groups until the
-- transaction ends.
drop trigger if exists verification_owe_group_merge_window_merge_groups_insert on public.merge_window_merge_groups;
drop trigger if exists verification_owe_group_merge_window_merge_groups_update on public.merge_window_merge_groups;
drop trigger if exists verification_owe_group_merge_window_merge_groups_delete on public.merge_window_merge_groups;
drop trigger if exists verification_bind_group_merge_window_merge_groups on public.merge_window_merge_groups;
drop function if exists public.verification_owe_group_on_merge_window_merge_groups();
drop function if exists public.verification_bind_group_on_merge_window_merge_groups();
