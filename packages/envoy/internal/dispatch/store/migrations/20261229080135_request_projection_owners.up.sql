-- Authorized writes must preserve derived values across ancestors and descendants hidden from their writer.
alter function public.priority_members_recompute(text[], text, boolean) security definer;
alter function public.priority_members_recompute(text[], text, boolean) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.priority_members_recompute(text[], text, boolean) from public;
grant execute on function public.priority_members_recompute(text[], text, boolean) to dispatch_app;

alter function public.issue_resolved_recompute(text[], boolean) security definer;
alter function public.issue_resolved_recompute(text[], boolean) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.issue_resolved_recompute(text[], boolean) from public;
grant execute on function public.issue_resolved_recompute(text[], boolean) to dispatch_app;
