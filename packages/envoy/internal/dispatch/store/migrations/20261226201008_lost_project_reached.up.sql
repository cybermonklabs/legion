-- 20261226201008_lost_project_reached.up.sql — the projects a session's person lost, recorded by
-- the database.
--
-- The release before this one can still serve while this one removes a person's grant or gives a
-- project to another owner. It hides the person's session from them by a row of
-- session_reached_projects, which its own code writes with each such change and this release's code
-- does not. So the database writes that row for either release: one trigger runs when a person's row
-- leaves project_access, the other when projects.owner changes.
--
-- Each function writes a (session, project) row for every session tied to the person in
-- session_owners, where the project still exists, the person no longer sees it and no row holds the
-- pair. Who sees a project is the release before's rule, whole: a group admits only its full
-- members, and on a public project a person with no people row counts as a full member. Neither
-- trigger covers a group's removal, a change of a group's members or a change of a member's kind.
--
-- The functions run as their owner, because row security refuses the request role every row of
-- session_reached_projects: run as that role, they would fail the change that fired them.
--
-- Locks: `create trigger` takes SHARE ROW EXCLUSIVE, which a writer holds up and a reader does not.
-- Every event of a project updates projects. So both tables are locked at once with NOWAIT, no
-- request queues behind the migration, and the runner tries again until no writer holds either.
--
-- This reads and rewrites no stored row. An image rollback needs nothing undone: the release before
-- makes the same record and writes a pair only where no row holds it. Drop both triggers no later
-- than session_reached_projects, since a trigger left behind would make each removal of a person's
-- grant or each change of owner fail.
set local lock_timeout = '500ms';

create function public.record_project_grant_removed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.session_reached_projects (session_id, project_key)
  select distinct tied.session_id, lost.key
  from public.session_owners tied
  join public.projects lost on lost.key = old.project_key
  left join public.people tied_person on tied_person.email = tied.login
  where tied.login = old.principal
    and not coalesce((lost.owner = tied.login
      or exists (
        select 1 from public.project_access listed
        where listed.project_key = lost.key and listed.principal_kind = 'person' and listed.principal = tied.login
        offset 0)
      or exists (
        select 1
        from public.project_access listed
        join public.access_group_members member on member.group_name = listed.principal
        join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
        where listed.project_key = lost.key and listed.principal_kind = 'group' and member.person = tied.login
        offset 0)
      or (lost.visibility = 'public' and coalesce(tied_person.member_kind, 'full') = 'full')), false)
    and not exists (
      select 1 from public.session_reached_projects recorded
      where recorded.session_id = tied.session_id and recorded.project_key = lost.key);
  return null;
end
$$;
revoke all on function public.record_project_grant_removed() from public;

create function public.record_project_owner_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.session_reached_projects (session_id, project_key)
  select distinct tied.session_id, lost.key
  from public.session_owners tied
  join public.projects lost on lost.key = new.key
  left join public.people tied_person on tied_person.email = tied.login
  where tied.login = old.owner
    and not coalesce((lost.owner = tied.login
      or exists (
        select 1 from public.project_access listed
        where listed.project_key = lost.key and listed.principal_kind = 'person' and listed.principal = tied.login
        offset 0)
      or exists (
        select 1
        from public.project_access listed
        join public.access_group_members member on member.group_name = listed.principal
        join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
        where listed.project_key = lost.key and listed.principal_kind = 'group' and member.person = tied.login
        offset 0)
      or (lost.visibility = 'public' and coalesce(tied_person.member_kind, 'full') = 'full')), false)
    and not exists (
      select 1 from public.session_reached_projects recorded
      where recorded.session_id = tied.session_id and recorded.project_key = lost.key);
  return null;
end
$$;
revoke all on function public.record_project_owner_changed() from public;

lock table public.projects, public.project_access in share row exclusive mode nowait;

create trigger project_access_grant_removed_reached after delete on public.project_access
  for each row when (old.principal_kind = 'person')
  execute function public.record_project_grant_removed();

create trigger projects_owner_changed_reached after update of owner on public.projects
  for each row when (old.owner is not null and old.owner is distinct from new.owner)
  execute function public.record_project_owner_changed();
