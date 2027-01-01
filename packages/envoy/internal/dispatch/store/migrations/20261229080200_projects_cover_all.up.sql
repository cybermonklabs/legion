create function public.dispatch_projects_cover_all(projects text[]) returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select not exists (select p.key from public.projects p except select unnest($1))
$$;
revoke all on function public.dispatch_projects_cover_all(text[]) from public;
grant execute on function public.dispatch_projects_cover_all(text[]) to dispatch_app;
