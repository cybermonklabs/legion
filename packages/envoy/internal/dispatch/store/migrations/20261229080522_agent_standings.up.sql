-- An agent is hidden from a reader where the project that Dispatch stores for it is. The policy of agent_sessions hides
-- that row, so to dispatch_app a hidden agent and one without a row look the same. This function runs as the tables'
-- owner and says of each id that it is given, and of no other, whether the stored project is hidden from the caller. The
-- owner beside an id is the person that the record names for the agent, null where it names none, and comes back as given.
-- An agent without a stored project is named to every full member. Its title and directory come from its work, though, and
-- that can have been in a hidden project: one that a credential of the agent listed, or, where a credential had no list,
-- any that the person behind it sees. What those persons see is worked out here, at the read, so a title comes back once
-- the person has left the project. Where no use of the agent is recorded, one by nobody known is assumed.
-- The project that a record names for an agent can be one that nobody has made, and that hides no agent. The policy of
-- projects makes such a name and a hidden project look the same, so the second function answers as the owner, too.
create function public.dispatch_agent_standings(asked text[], owners text[]) returns table (id text, owner text, standing text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with hidden as materialized (
    select p.key, p.owner, p.visibility from public.projects p where p.key not in (select unnest((select public.dispatch_viewer_projects())))
  ), named as materialized (
    select a.id, a.owner, t.project_key, t.target_project_keys, coalesce(t.used_without_list_by, array['']) as people
      from unnest(asked, owners) as a(id, owner)
      left join public.agent_sessions t on t.id = a.id
  ), insiders as materialized (
    /* project access: PeopleSeeingProjectsSQLIn */ select p.owner as person from hidden p where p.owner is not null
		union select listed.principal from hidden p
			join public.project_access listed on listed.project_key = p.key and listed.principal_kind = 'person'
		union select member.person from hidden p
			join public.project_access listed on listed.project_key = p.key and listed.principal_kind = 'group'
			join public.access_group_members member on member.group_name = listed.principal
		union select everyone.email from public.people everyone
			where everyone.member_kind = 'full' and exists (select from hidden p where p.visibility = 'public')
		union select '' from hidden
  )
  select n.id, n.owner,
    case when n.project_key is null then 'untitled' when n.project_key in (select unnest((select public.dispatch_viewer_projects()))) then 'placed' else 'hidden' end
    from named n
   where n.project_key is not null
      or exists (select from hidden h where h.key = any(n.target_project_keys))
      or exists (select from unnest(n.people) used(person) where used.person in (select i.person from insiders i))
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
