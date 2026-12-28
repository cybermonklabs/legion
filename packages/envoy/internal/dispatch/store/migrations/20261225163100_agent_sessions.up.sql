-- 20261225163100_agent_sessions.up.sql — one row for each agent session: the project it belongs to
-- and who has used it.
--
-- store.RecordSessionUse writes the row at a session's first use, before the session's first write.
-- project_key is the project of the first credential that is held to one, and never changes after.
-- placed_by_broker is true where a broker token gave it, false where a limited member's personal token
-- did, and null while the session has no project. person is the only person whose credentials have
-- used the session, and null once another person's credential, or one of no person, has.
-- target_project_keys holds each project that a credential of the session was held to. A session that
-- wrote before this migration counts as used by more than one person: its first use finds those
-- writes, and store.FillKeys stores a row for each such session, with the projects that its stored
-- actors name.
-- used_without_list_by holds each person who used the session with a credential that had no list of
-- projects, and an empty text for such a use by no person. It is empty where every use had a list, and
-- null where nothing is recorded.
--
-- This makes a new table. It reads and changes no stored row, and the release before names it
-- nowhere, so a rollback is an image rollback.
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
