-- A visible-row write must refresh stored projections from hidden ancestors and descendants too.
-- A session title's upsert must reach the existing title even when its writer cannot read it.
-- Only the recomputes have invoker-run callers that need dispatch_app's EXECUTE privilege.

alter function public.priority_members_recompute(text[], text, boolean) security definer;
alter function public.priority_members_recompute(text[], text, boolean) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.priority_members_recompute(text[], text, boolean) from public;
grant execute on function public.priority_members_recompute(text[], text, boolean) to dispatch_app;

alter function public.issue_resolved_recompute(text[], boolean) security definer;
alter function public.issue_resolved_recompute(text[], boolean) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.issue_resolved_recompute(text[], boolean) from public;
grant execute on function public.issue_resolved_recompute(text[], boolean) to dispatch_app;

alter function public.events_session_title() security definer;
alter function public.events_session_title() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.events_session_title() from public;
