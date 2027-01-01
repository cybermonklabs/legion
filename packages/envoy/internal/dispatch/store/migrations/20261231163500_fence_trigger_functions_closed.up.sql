-- 20261231163500_fence_trigger_functions_closed.up.sql: PUBLIC can bind the trigger functions of the Legion fence and
-- of the role-holder revision no more, as 20261229060000_trigger_functions_closed ended it for the functions that stood
-- before it.
--
-- PostgreSQL asks for EXECUTE on a trigger's function when the trigger is made, not when it fires, so the triggers that
-- stand go on for every writer. Only the rights of two functions change: that locks no table, and an image rollback
-- needs nothing.

revoke execute on function public.issue_role_holders_revise() from public;
revoke execute on function public.legion_fence_activation() from public;
