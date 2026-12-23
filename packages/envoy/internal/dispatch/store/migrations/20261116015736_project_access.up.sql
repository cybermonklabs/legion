-- replaces: 20261116015736_project_access.up.sql sha256:9fc0b4afc227c7b201fa055981cc69b2f2353d64f71c067d0b7fc6100ab34564
-- replaces: 20261116015736_project_access.up.sql sha256:cb5d1e2f09dadfdd9761e3254b2cf4a5cf1a38ab6b99655fed1e8b08d435a91f
-- replaces: 20261116015736_project_access.up.sql sha256:acff990627086b498d51dbe3e1145499965939a5f809ab4d632dffa851cf363e
--
-- 20261116015736_project_access.up.sql — who may see a project: its owner, its access list, the
-- groups that list names, and whether the project is public or private.
--
-- The schema lets a Dispatch project be private, so that only its people and its agents see it,
-- though no route makes one private: PUT /api/v2/projects/{key}/access refuses the switch (409
-- PRIVATE_SWITCH_UNAVAILABLE). This migration stores what that rule reads
-- (internal/dispatch/access, access.go):
--
-- - projects.owner, a non-empty lowercase login (its check): the person who, beside a deployment
-- administrator (DISPATCH_ADMINS), changes the project's visibility and owner through
-- PUT /api/v2/projects/{key}/access (a switch to private is refused, 409
-- PRIVATE_SWITCH_UNAVAILABLE), and the persons on its access list through PUT and DELETE
-- /api/v2/projects/{key}/access/persons/{email} (model.ProjectAccess). No foreign key holds it: a
-- project is never left without one by a write
-- (projects_owner_kept, below), and a project the fill cannot give one is named at boot by
-- projectowners.EnsureProjectOwners, which DISPATCH_PROJECT_OWNER_FALLBACK or `envoy-dispatch
-- project-owner` repairs (`docs/site/src/content/docs/dispatch/server/project-ownership.md`). -
-- projects.visibility, `public` (every full member sees the project) or `private`. -
-- project_access, the people and groups a project's owner lists. principal is a person's
-- lowercase email or a group's name. - access_groups, each with its one owner, the full member
-- who made it or was given it, and access_group_members, its people. Only a full member is ever
-- admitted through a group. - people.member_kind, `full` for everyone who has signed in so far,
-- or `restricted` for a person from outside the sign-in domain whom some project names directly.
-- - agent_tokens.projects, the projects a personal token may use; empty for a token that names
-- none, which is every token minted before this release. - session_projects, which projects a
-- session has acted in, and session_projects_filled, the one row that says every older event's
-- pairs are recorded. No code outside the tests inserts a row of either table. session_projects
-- has no unique key: one would make a write that records a pair wait for another open transaction
-- that records the same pair, inside two writers that may hold crossed issue locks, which is a
-- deadlock; so a pair can stand twice, and every read asks whether a row exists. Nor has it a
-- foreign key to projects: the key's check would take a share lock on the project row inside the
-- event step of a session's write, which the store's lock order (api's
-- TestEveryApiStoreWriterTakesTheStoreLockOrder) puts last, after the issue or document the write
-- owns. A project's delete sweeps its rows instead (projects_session_projects_swept, below). The
-- readers (session_clause_visible, session_content_visible) test a row's project_key against the
-- projects the viewer sees. Only one arm of session_clause_visible joins a row to projects, and it
-- counts only a private project's row against the session. Every other arm that looks for a row
-- of a project the viewer does not see finds a gone project's row too, and some arms count any row
-- the session has.
--
-- **Every project's owner.** The fill gives each project its default assignee as owner where a
-- `people` row holds that email (the join 20261111210103 reads its defaults through): a person
-- who has signed in. A project whose default names nobody who signed in keeps a null owner here;
-- the boot names any left and fills them from DISPATCH_PROJECT_OWNER_FALLBACK, or refuses to
-- serve (projectowners.EnsureProjectOwners). The project-ownership guide gives the diagnostic
-- query and both supported repairs. Two triggers keep the rule from here on, in place of a
-- not-null check: a NOT VALID check would still refuse every later update of a project the fill
-- left without an owner, and every issue create moves projects.next_number.
--
--   - projects_owner_from_default, before insert: a project created with no owner takes its
--     default assignee, which is never null (20261111210103). So every insert stores an owner
--     while the trigger is enabled, the seed's, the tests' and the release before this one's
--     included (a few tests disable it to seed a project with no owner), and no insert site of
--     the 93 files that wrote projects when this migration shipped had to change.
--   - projects_owner_kept, before update of owner: a write that would clear a stored owner is
--     refused with check_violation (23514).
--
-- **Expand only.** Every column is added nullable or with a constant default, so the release
-- before this one reads and writes the schema as it did: its project create takes an owner from
-- the insert trigger, and nothing it runs reads or writes the other new columns or tables.
-- Adding a column with a constant default rewrites no row (Postgres 11 on), and each new check is
-- on its new column alone, whose every existing row takes the default or null, so no row is
-- refused; Postgres reads each table once to validate its new checks. The fill writes the new
-- owner column of every project whose default names a person;
-- projects is a small table, read and written here under its own ACCESS EXCLUSIVE lock, which the
-- ALTER takes anyway. The three tables are locked first, in one order, so no ALTER upgrades a
-- lock it already holds.
--
-- Its identifier is the UTC moment it was written, as `migrationid` requires of every migration
-- past the numbered series, which closed at 0161.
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
