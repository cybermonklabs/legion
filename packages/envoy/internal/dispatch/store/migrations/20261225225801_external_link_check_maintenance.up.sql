-- External-link triggers record owed check reads in server-only storage without granting request access to that storage.
-- Role protection maintenance must not replace by-session claims or proof; semantic legacy writes still mirror as SECURITY INVOKER.
-- Only function and trigger metadata changes; earlier builds retain their writers and need only an image rollback.
set local lock_timeout = '500ms';
alter function public.check_states_owe_external_link() security definer;
alter function public.check_states_owe_external_link() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_external_link() from public;
create or replace trigger role_holders_mirror
after insert or update of issue_key, role, session, recorded_at, daemon_proven or delete on public.issue_role_holders
for each row execute function public.role_holders_mirror();
