-- An agent is hidden from a reader where the project that Dispatch stores for it is. The policy of agent_sessions hides
-- that row, so to dispatch_app a hidden agent and one without a row look the same. This function runs as the tables'
-- owner and says of each id that it is given, and of no other, whether the stored project is hidden from the caller. The
-- owner beside an id is the person that the record names for the agent, null where it names none, and comes back as given.
-- The project that a record names for an agent can be one that nobody has made, and that hides no agent. The policy of
-- projects makes such a name and a hidden project look the same, so the second function answers as the owner, too.
create function public.dispatch_agent_standings(asked text[], owners text[]) returns table (id text, owner text, standing text)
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
create function public.dispatch_hidden_projects(asked text[]) returns table (key text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.key
    from public.projects t
   where t.key = any(asked)
     and t.key not in (select unnest((select public.dispatch_viewer_projects())))
$$;
revoke all on function public.dispatch_hidden_projects(text[]) from public;
grant execute on function public.dispatch_hidden_projects(text[]) to dispatch_app;
