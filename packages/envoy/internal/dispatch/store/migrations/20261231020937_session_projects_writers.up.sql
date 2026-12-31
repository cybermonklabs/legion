-- 20261231020937_session_projects_writers.up.sql: records which projects each session worked in.
--
-- packages/envoy/ARCHITECTURE.md gives the rules of session_projects. This migration writes it, and
-- then the row of session_projects_filled that lets the readers use it.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on events and on issue_sessions. An append locks
-- both too, so the first statement takes them at once, and the runner tries again after a refusal.
-- Appends wait from there to the commit. The fill reads session_projects once, by except: a
-- subquery for each row would read the rows that the fill itself adds, again for every row.
--
-- The row's time is this file's own, not that of the run: the baseline's proof wants two databases
-- migrated from empty to hold the same row. schema_migrations has the time of the run.
--
-- The way back is an image rollback alone: the release before writes neither table.
set local lock_timeout = '500ms';
lock table public.events, public.issue_sessions in share row exclusive mode nowait;

create function public.events_session_projects_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  project text := coalesce(new.project_key, (select artifact.project_key from public.artifacts artifact where artifact.id = new.artifact_id));
begin
  insert into public.session_projects (session_id, project_key)
  select new.actor->>'id', project
   where project is not null
     and not exists (
       select from public.session_projects recorded
        where recorded.session_id = new.actor->>'id' and recorded.project_key = project);
  return null;
end
$$;
revoke all on function public.events_session_projects_inserted() from public;

create function public.issue_sessions_session_projects_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.session_projects (session_id, project_key)
  select new.session_id, split_part(new.issue_key, '-', 1)
   where not exists (
     select from public.session_projects recorded
      where recorded.session_id = new.session_id and recorded.project_key = split_part(new.issue_key, '-', 1));
  return null;
end
$$;
revoke all on function public.issue_sessions_session_projects_inserted() from public;

create trigger events_session_projects_inserted
  after insert on public.events
  for each row when (new.issue_key is null and (new.project_key is not null or new.artifact_id is not null)
    and new.actor->>'kind' = 'session' and new.actor->>'id' <> '')
  execute function public.events_session_projects_inserted();

create trigger issue_sessions_session_projects_inserted
  after insert on public.issue_sessions
  for each row when (new.session_id <> '')
  execute function public.issue_sessions_session_projects_inserted();

insert into public.session_projects (session_id, project_key)
select worked.session_id, project.key
  from public.issue_sessions worked
  join public.projects project on project.key = split_part(worked.issue_key, '-', 1)
 where worked.session_id <> ''
except
select session_id, project_key from public.session_projects;

insert into public.session_projects_filled (filled_at)
select '2026-12-31 02:09:37+00' where not exists (select from public.session_projects_filled);
