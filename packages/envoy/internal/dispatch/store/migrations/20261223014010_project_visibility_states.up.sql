-- A project's closing mark and visibility revision, one row for each project, which every answer
-- that states the project's visibility reads in the same statement as the project
-- (access.ReadProject, access.Answer). closing is true while the project's switch to private is
-- closing: its visibility still reads public, and every Envoy delivery path treats it as private;
-- closing_since is when it began, the age a gauge reads, and the check holds the two together.
-- visibility_revision is an integer of microseconds that rises at each write of the project's
-- visibility or closing mark and at each Dispatch process's start
-- (access.RaiseEveryVisibilityRevision); no process answers below one it answered, also after a
-- restore of the database (access.ServedRevisions).
--
-- The rule is the database's, so every writer keeps it: an older build in a rollout, a rollback
-- image, cmd/dispatch-seed and a plain SQL statement. next_visibility_revision is every raise:
-- above the row's last value, above a floor the caller has served and above the database clock in
-- microseconds, which keeps a revision below 2^53, so a JavaScript reader reads it exactly.
-- projects_visibility_state_made gives each new project its row. projects_visibility_written
-- raises the row at each statement that sets projects.visibility, whatever it writes, ends the
-- closing at a write of public, and refuses a write of private on a closing project; it reads
-- closing in its own update, under the state row's lock, so it sees a closing that committed while
-- it waited. project_visibility_states_closing_written raises the row at each write of closing,
-- an insert included, stamps closing_since where the row starts closing, and refuses a row that
-- starts closing on a project that is not public. A closing project's switch to private therefore
-- writes closing false before the visibility, in one transaction. A statement that sets only
-- visibility_revision or closing_since fires none of the triggers. A project with no state row is
-- a fault, never a project at revision 0: a write of its visibility raises an error naming it, and
-- each read answers access.ErrProjectVisibilityStateMissing.
--
-- A new table, functions and triggers, filled from projects at the end: no existing row is
-- rewritten. The foreign key and the trigger creations take SHARE ROW EXCLUSIVE on projects until
-- the migration commits, which holds off writes of projects for the migration's length and no
-- read of them, and keeps any project from being inserted between the insert trigger and the fill.
-- The release before this one neither reads nor writes the table, and never writes closing, so no
-- rule of the table refuses a write it makes, while its project inserts and visibility writes fire
-- the triggers and keep the table whole; the foreign key's on delete cascade keeps its project
-- deletes working. Each wait for a lock ends at the 500 ms lock_timeout below, applying nothing,
-- and the runner applies the migration again. A rollback is an image change: the table, its
-- functions and its triggers stay and keep working under the earlier build.
set local lock_timeout = '500ms';

create table project_visibility_states (
  project_key text primary key references projects (key) on delete cascade,
  closing boolean not null default false,
  closing_since timestamptz,
  visibility_revision bigint not null,
  constraint project_visibility_states_closing_since_check check (closing = (closing_since is not null))
);

create function next_visibility_revision(last_revision bigint, served_floor bigint) returns bigint
  language sql volatile as $$
  select greatest(last_revision + 1, served_floor + 1, (extract(epoch from clock_timestamp()) * 1000000)::bigint + 1)
$$;

create function projects_visibility_state_made() returns trigger language plpgsql as $$
begin
  insert into project_visibility_states (project_key, visibility_revision)
  values (new.key, next_visibility_revision(0, 0));
  return null;
end $$;

create trigger projects_visibility_state_made after insert on projects
  for each row execute function projects_visibility_state_made();

create function projects_visibility_written() returns trigger language plpgsql as $$
declare
  closing_after boolean;
begin
  update project_visibility_states
  set visibility_revision = next_visibility_revision(visibility_revision, 0),
    closing = closing and new.visibility <> 'public'
  where project_key = new.key
  returning closing into closing_after;
  if not found then
    raise exception 'project % has no visibility state row', new.key;
  end if;
  if closing_after and new.visibility = 'private' then
    raise exception 'project % is closing, so it stays public until its closing ends', new.key
      using errcode = 'check_violation', constraint = 'project_visibility_states_closing_public';
  end if;
  return null;
end $$;

create trigger projects_visibility_written after update of visibility on projects
  for each row execute function projects_visibility_written();

create function project_visibility_states_closing_written() returns trigger language plpgsql as $$
begin
  new.visibility_revision := next_visibility_revision(greatest(old.visibility_revision, new.visibility_revision), 0);
  if not new.closing then
    new.closing_since := null;
  elsif coalesce(old.closing, false) then
    new.closing_since := old.closing_since;
  else
    if not exists (select 1 from projects where key = new.project_key and visibility = 'public') then
      raise exception 'project % is not public, so it cannot start closing', new.project_key
        using errcode = 'check_violation', constraint = 'project_visibility_states_closing_public';
    end if;
    new.closing_since := clock_timestamp();
  end if;
  return new;
end $$;

create trigger project_visibility_states_closing_written before insert or update of closing on project_visibility_states
  for each row execute function project_visibility_states_closing_written();

insert into project_visibility_states (project_key, visibility_revision)
select key, next_visibility_revision(0, 0) from projects
on conflict do nothing;
