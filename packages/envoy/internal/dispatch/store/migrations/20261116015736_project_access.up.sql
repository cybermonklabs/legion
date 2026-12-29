-- replaces: 20261116015736_project_access.up.sql sha256:9fc0b4afc227c7b201fa055981cc69b2f2353d64f71c067d0b7fc6100ab34564
-- replaces: 20261116015736_project_access.up.sql sha256:cb5d1e2f09dadfdd9761e3254b2cf4a5cf1a38ab6b99655fed1e8b08d435a91f
-- replaces: 20261116015736_project_access.up.sql sha256:acff990627086b498d51dbe3e1145499965939a5f809ab4d632dffa851cf363e
lock table projects, people, agent_tokens in access exclusive mode;

alter table projects
  add column owner text check (owner <> '' and owner = lower(owner)),
  add column visibility text not null default 'public' check (visibility in ('public', 'private'));

alter table people
  add column member_kind text not null default 'full' check (member_kind in ('full', 'restricted'));

alter table agent_tokens
  add column projects text[] not null default '{}' check (cardinality(projects) <= 16);

create table project_access (
  project_key text not null references projects (key) on delete cascade,
  principal_kind text not null check (principal_kind in ('person', 'group')),
  principal text not null check (principal <> '' and principal = lower(principal)),
  -- The actor that listed the principal (model.Actor's jsonb, as events.actor stores it).
  added_by jsonb not null,
  added_at timestamptz not null default now(),
  primary key (project_key, principal_kind, principal)
);

-- The reverse reads: the projects that list one person directly (outside sign-in's
-- access.Listed) or one group (a group's delete, and the group arm of the rule).
create index project_access_principal on project_access (principal_kind, principal);

create table access_groups (
  name text primary key check (name ~ '^[a-z0-9][a-z0-9._-]{0,62}$'),
  -- The full member who made the group or was given it; only that person changes its members or
  -- deletes it.
  owner text not null check (owner <> '' and owner = lower(owner)),
  created_at timestamptz not null default now()
);

create table access_group_members (
  group_name text not null references access_groups (name) on delete cascade,
  person text not null check (person <> '' and person = lower(person)),
  primary key (group_name, person)
);

create index access_group_members_person on access_group_members (person);

create table session_projects (
  session_id text not null check (session_id <> ''),
  project_key text not null check (project_key <> ''),
  first_at timestamptz not null default now()
);

create index session_projects_pair on session_projects (session_id, project_key);
create index session_projects_project on session_projects (project_key);

create table session_projects_filled (
  filled_at timestamptz not null default now()
);

create function projects_session_projects_swept() returns trigger
language plpgsql as $$
begin
  delete from session_projects where project_key = old.key;
  return old;
end $$;

create trigger projects_session_projects_swept
  after delete on projects
  for each row execute function projects_session_projects_swept();

update projects p
set owner = p.default_assignee
where p.owner is null
  and exists (select 1 from people person where person.email = p.default_assignee);

create function projects_owner_from_default() returns trigger
language plpgsql as $$
begin
  new.owner := coalesce(new.owner, new.default_assignee);
  return new;
end $$;

create trigger projects_owner_from_default
  before insert on projects
  for each row execute function projects_owner_from_default();

create function projects_owner_kept() returns trigger
language plpgsql as $$
begin
  if old.owner is not null and new.owner is null then
    raise exception using
      errcode = 'check_violation',
      message = format('project %s keeps its owner: a write cannot clear it; give the project to another full member instead', old.key);
  end if;
  return new;
end $$;

create trigger projects_owner_kept
  before update of owner on projects
  for each row execute function projects_owner_kept();
