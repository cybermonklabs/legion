-- A write of an external link records owed check reads in server-only storage, which no request may write itself.
-- Only the function's rights change; earlier builds retain their writers and need only an image rollback.
alter function public.check_states_owe_external_link() security definer;
alter function public.check_states_owe_external_link() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_external_link() from public;
