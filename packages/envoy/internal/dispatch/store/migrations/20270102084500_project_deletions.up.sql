-- 20270102084500_project_deletions.up.sql: the projects that a person deleted.
--
-- A row says that the project is deleted now, who deleted it and when. The delete of a project erases
-- nothing: the project keeps its row in projects, its key, its issues and its documents. Lists of
-- several projects leave it out, and writes to it are refused. A restore removes the row. The record of
-- past deletes and restores stays in the event log (project.access_changed).
--
-- The mark has a table of its own because a new column of projects would take ACCESS EXCLUSIVE on a table that
-- almost every request reads.
--
-- Locks: the foreign key takes SHARE ROW EXCLUSIVE on projects, which waits for the writers of that table and
-- holds up new ones. So the file takes the lock at once or fails, and the runner tries it again. A release before
-- this one does not name project_deletions, so it shows a deleted project as before.
set local lock_timeout = '500ms';
lock table "public"."projects" in share row exclusive mode nowait;

create table public.project_deletions (
  project_key text primary key references public.projects(key),
  deleted_at timestamptz not null,
  deleted_by jsonb not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key, deleted_at, deleted_by) on public.project_deletions to dispatch_reader;
  end if;
end
$$;
