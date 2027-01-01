-- CI-attester maintenance must read cross-project results without giving request SQL access to those results or server work.
alter function public.check_states_owe_ci_attesters(text[]) security definer;
alter function public.check_states_owe_ci_attesters(text[]) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_ci_attesters(text[]) from public, dispatch_app;
alter function public.merge_window_workflow_rows() security definer;
alter function public.merge_window_workflow_rows() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.merge_window_workflow_rows() from public, dispatch_app;
alter function public.check_states_owe_ci_role_holders() security definer;
alter function public.check_states_owe_ci_role_holders() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_ci_role_holders() from public, dispatch_app;
