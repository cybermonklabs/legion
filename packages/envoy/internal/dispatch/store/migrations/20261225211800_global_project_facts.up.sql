-- A supplied viewer's project privacy predicates read present project facts beyond request row filtering.
create function public.dispatch_project_hidden_private(project_key text, projects text[]) returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (
    select from public.projects p
    where p.key = $1 and p.visibility is distinct from 'public'
      and not coalesce(p.key = any($2), false)
  )
$$;
revoke all on function public.dispatch_project_hidden_private(text, text[]) from public;
grant execute on function public.dispatch_project_hidden_private(text, text[]) to dispatch_app;
