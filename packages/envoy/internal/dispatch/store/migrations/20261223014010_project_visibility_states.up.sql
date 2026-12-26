-- Database triggers keep every visibility writer consistent, including an older serving build
-- and plain SQL. An image rollback leaves these additive rules in place.
-- Creating the triggers takes SHARE ROW EXCLUSIVE on projects until commit, blocking writes but
-- not reads and preventing an insert between trigger creation and the fill.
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
  insert into project_visibility_states as state (project_key, visibility_revision)
  values (new.key, next_visibility_revision(0, 0))
  on conflict (project_key) do update
  set visibility_revision = next_visibility_revision(state.visibility_revision, 0),
    closing = state.closing and new.visibility <> 'public'
  returning state.closing into closing_after;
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
