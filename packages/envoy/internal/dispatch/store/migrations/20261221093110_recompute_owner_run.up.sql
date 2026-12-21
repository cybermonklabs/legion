-- A change to an issue can update the resolved rows of descendants the writer cannot read.
alter function public.issue_resolved_recompute(text[], boolean) security definer;
alter function public.issue_resolved_recompute(text[], boolean) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.issue_resolved_recompute(text[], boolean) from public;
grant execute on function public.issue_resolved_recompute(text[], boolean) to dispatch_app;
