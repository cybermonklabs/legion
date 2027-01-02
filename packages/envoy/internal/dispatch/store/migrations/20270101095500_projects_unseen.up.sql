-- A request under the row policies can't tell a project that is hidden from it from a key that no project holds. An access
-- rule needs the difference, so this function runs as the tables' owner. It answers of the keys that it is given alone.
create function public.dispatch_projects_unseen(asked text[], seen text[]) returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select from public.projects p where p.key = any($1) and p.key <> all($2))
$$;
revoke all on function public.dispatch_projects_unseen(text[], text[]) from public;
grant execute on function public.dispatch_projects_unseen(text[], text[]) to dispatch_app;
