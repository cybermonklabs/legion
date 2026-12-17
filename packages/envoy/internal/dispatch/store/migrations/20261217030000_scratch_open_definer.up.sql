-- 20261217030000_scratch_open_definer.up.sql — a control, never merged: a security definer function with
-- PUBLIC's default EXECUTE, which TestNoOwnerRunFunctionIsOpenToTheReadLogin must name.
create function public.scratch_open_definer() returns boolean
language sql stable security definer set search_path = pg_catalog, public
as $$ select true $$;
