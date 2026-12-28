create or replace function public.dispatch_agent_standings(asked text[], owners text[]) returns table (id text, owner text, standing text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select named.id, named.owner, case when t.project_key in (select unnest((select public.dispatch_viewer_projects()))) then 'placed' else 'hidden' end
    from unnest(asked, owners) as named(id, owner)
    join public.agent_sessions t on t.id = named.id
   where t.project_key is not null
$$;
revoke all on function public.dispatch_agent_standings(text[], text[]) from public;
grant execute on function public.dispatch_agent_standings(text[], text[]) to dispatch_app;
alter table public.agent_sessions drop column used_without_list;
