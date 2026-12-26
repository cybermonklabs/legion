-- Inline viewer resolution reads deployment privacy in the protected statement's snapshot.
create function public.dispatch_any_project_private() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select from public.projects p where p.visibility = 'private')
$$;
revoke all on function public.dispatch_any_project_private() from public;
grant execute on function public.dispatch_any_project_private() to dispatch_app;
