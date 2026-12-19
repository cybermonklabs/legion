-- 20261219094000_control_unpinned_definer.up.sql — a control, never merged. An owner-run function
-- whose search_path leaves out pg_temp, closed to PUBLIC so that only
-- store.TestEveryOwnerRunFunctionPinsItsPath names it.
create function public.scratch_unpinned_definer() returns boolean
language sql stable security definer set search_path = pg_catalog, public
as $$ select true $$;
revoke execute on function public.scratch_unpinned_definer() from public;
grant execute on function public.scratch_unpinned_definer() to dispatch_app;
