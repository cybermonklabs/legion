-- 20261216200500_control_owner_run_function.up.sql — a control, never merged.
--
-- It makes a security definer function with the default privileges, named outside the dispatch_
-- prefix so that TestEveryRuleFunctionRunsOnMainsSchema's coverage check does not also fire, so PUBLIC, and with it the
-- read login, holds EXECUTE on a function that runs past every policy.
-- store.TestNoOwnerRunFunctionIsOpenToTheReadLogin must fail naming it.
create function public.scratch_open_definer() returns boolean
language sql stable security definer set search_path = pg_catalog, public
as $$ select true $$;
