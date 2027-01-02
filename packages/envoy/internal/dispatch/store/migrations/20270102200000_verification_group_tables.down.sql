-- Rollback of 20270102200000_verification_group_tables: it drops the verification writer's merge
-- group tables and their functions. Run the rollbacks of 20270102200100 to 20270102200500 first,
-- since their triggers call these functions, and only with no process of that release serving. The
-- marks, the bindings and the group decisions it drops are lost; a later release binds and decides
-- each live group again from the next read of the merge queue.
drop function if exists public.verification_bind_stored_groups(text);
drop function if exists public.verification_bind_groups(text, jsonb);
drop function if exists public.verification_owe_group_bind(text);
drop function if exists public.verification_owe_group(text, text[]);
drop table if exists public.verification_group_decisions;
drop table if exists public.verification_group_members;
drop table if exists public.verification_owed_group_binds;
drop table if exists public.verification_owed_groups;
drop sequence if exists public.verification_owed_groups_marks;
