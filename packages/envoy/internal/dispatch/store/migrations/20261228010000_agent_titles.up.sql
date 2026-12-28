-- An agent without a project of its own is named to every full member. Its title and directory come from its work, and
-- that can have been in a project which is hidden from the reader: one that a credential of the agent listed, or, where
-- a credential had no list, any project that its person sees. used_without_list is true once a credential without a list
-- has used the agent, false while each one had a list, and null where that is not known, which counts as true.
--
-- This adds an empty column and replaces a function whose callers know both forms of its answer. It rewrites no stored
-- row, and the release before names the column nowhere, so a rollback is an image rollback.
alter table public.agent_sessions add column used_without_list boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (used_without_list) on public.agent_sessions to dispatch_reader;
  end if;
end
$$;
create or replace function public.dispatch_agent_standings(asked text[], owners text[]) returns table (id text, owner text, standing text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with hidden as materialized (
    select p.key, p.owner, p.visibility from public.projects p where p.key not in (select unnest((select public.dispatch_viewer_projects())))
  ), named as materialized (
    select a.id, a.owner, t.project_key, t.target_project_keys, coalesce(t.used_without_list, true) as unlisted,
      coalesce(nullif(lower(btrim(a.owner)), ''), t.person) as person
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
  )
  select n.id, n.owner,
    case when n.project_key is null then 'untitled' when n.project_key in (select unnest((select public.dispatch_viewer_projects()))) then 'placed' else 'hidden' end
    from named n
   where n.project_key is not null
      or exists (select from hidden h where h.key = any(n.target_project_keys))
      or n.unlisted and (n.person in (select i.person from insiders i) or n.person is null and exists (select from hidden))
$$;
