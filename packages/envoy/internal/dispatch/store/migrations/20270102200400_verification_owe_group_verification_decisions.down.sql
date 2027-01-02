-- Rollback of 20270102200400_verification_owe_group_verification_decisions: a member's new
-- decision no longer marks its merge group. Run it only with no process of that release serving.
-- The drop takes ACCESS EXCLUSIVE on verification_decisions until the transaction ends.
drop trigger if exists verification_owe_group_verification_decisions_insert on public.verification_decisions;
drop function if exists public.verification_owe_group_on_verification_decisions();
