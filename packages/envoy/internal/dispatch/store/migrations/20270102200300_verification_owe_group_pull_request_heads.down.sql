-- Rollback of 20270102200300_verification_owe_group_pull_request_heads: a member's new head no
-- longer marks its merge group. Run it only with no process of that release serving. Each drop takes
-- ACCESS EXCLUSIVE on pull_request_heads until the transaction ends.
drop trigger if exists verification_owe_group_pull_request_heads_insert on public.pull_request_heads;
drop trigger if exists verification_owe_group_pull_request_heads_update on public.pull_request_heads;
drop trigger if exists verification_owe_group_pull_request_heads_delete on public.pull_request_heads;
drop function if exists public.verification_owe_group_on_pull_request_heads();
