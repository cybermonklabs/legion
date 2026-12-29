-- Content writes maintain complete check obligations and approval stamps without granting request access to server-only work.
-- Only trigger-function metadata changes; earlier builds retain their writers and need only an image rollback.
alter function public.check_states_owe_result() security definer;
alter function public.check_states_owe_result() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_result() from public;
alter function public.check_states_owe_retraction() security definer;
alter function public.check_states_owe_retraction() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_retraction() from public;
alter function public.check_states_owe_check_block() security definer;
alter function public.check_states_owe_check_block() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_check_block() from public;
alter function public.check_states_notify_unstamped_publication() security definer;
alter function public.check_states_notify_unstamped_publication() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_notify_unstamped_publication() from public;
