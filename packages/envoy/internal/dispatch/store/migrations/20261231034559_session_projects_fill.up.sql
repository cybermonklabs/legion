-- 20261231034559_session_projects_fill.up.sql: writes the pairs of session and project of the acts
-- before the triggers of 20261231020937_session_projects_writers, and then the row of
-- session_projects_filled that lets the readers use session_projects.
--
-- It takes no lock on events or on issue_sessions, so no append waits for it, and it misses no act:
-- the migration before it got its lock only while no append was open. So this one sees every act
-- before the triggers, and every later act writes its own pair.
--
-- The conditions on events are those of the trigger's when. The `|| ''` keeps PostgreSQL from
-- reading the index of the sessions' acts as well, which holds every act of every session, beside
-- the index on artifact_id or on project_key, which holds few.
--
-- The fill reads session_projects once, by except: a subquery for each row would read the rows that
-- the fill itself adds, again for every row.
--
-- The row's time is this file's own, not that of the run: the baseline's proof wants two databases
-- migrated from empty to hold the same row. schema_migrations has the time of the run.
--
-- The way back is an image rollback alone: the release before writes neither table.
insert into public.session_projects (session_id, project_key)
select worked.session_id, project.key
  from (
    select session_id, split_part(issue_key, '-', 1) as project_key
      from public.issue_sessions
    union all
    select act.actor->>'id', document.project_key
      from public.events act
      join public.artifacts document on document.id = act.artifact_id
     where act.artifact_id is not null and act.issue_key is null and document.project_key is not null
       and (act.actor->>'kind') || '' = 'session'
    union all
    select act.actor->>'id', act.project_key
      from public.events act
     where act.project_key is not null and act.issue_key is null
       and (act.actor->>'kind') || '' = 'session'
  ) worked
  join public.projects project on project.key = worked.project_key
 where worked.session_id <> ''
except
select session_id, project_key from public.session_projects;

insert into public.session_projects_filled (filled_at)
select '2026-12-31 03:45:59+00' where not exists (select from public.session_projects_filled);
