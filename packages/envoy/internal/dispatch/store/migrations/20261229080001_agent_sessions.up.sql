-- One row for each agent session: the project that it belongs to and who has used it.
--
-- project_key is the project of the first credential of the session that is held to one. placed_by_broker is true where a
-- broker token gave it, false where a limited member's personal token did, and null while the session has no project.
-- person is the only person whose credentials have used the session, and null once another person's credential, or one of
-- no person, has. target_project_keys holds each project that a credential of the session was held to.
-- used_without_list_by holds each person who used the session with a credential that had no list of projects, and an empty
-- text for such a use by no person. It is empty where every use had a list, and null where nothing is recorded.
create table agent_sessions (
    id text primary key,
    project_key text,
    placed_by_broker boolean,
    person text,
    target_project_keys text[] not null default '{}',
    used_without_list_by text[],
    first_at timestamptz not null default now()
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, project_key, placed_by_broker, person, target_project_keys, used_without_list_by, first_at) on public.agent_sessions to dispatch_reader;
  end if;
end
$$;
