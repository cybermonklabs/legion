-- 20270102102101_owner_session_records.up.sql
--
-- One row for each session whose actor an owner runs, as that owner last sent it to
-- POST /api/v2/sessions/owner-record: the session's person, its actor, its state (suspended, running or
-- ended), since when it is suspended, its title, its machine group (host_label) and the project keys as
-- its token names them, an empty array where it names none. The lists of agents show a suspended session
-- from this row while the Envoy listener lists it unresponsive or no longer lists it, under the same
-- session id. An ended row stays, so that an older write sent late cannot list the session again. A
-- write stands only where its generation, the owner's time of its saved change in Unix nanoseconds, is
-- strictly greater than the row's.
--
-- The table is new, and the release before names it nowhere, so a rollback is an image rollback. The
-- read role (dispatch_reader) reads the columns, which hold no credential.
set local lock_timeout = '500ms';

create table public.owner_session_records (
  session_id text primary key,
  person text not null,
  atespace text not null,
  actor_uid text not null,
  state text not null check (state in ('suspended', 'running', 'ended')),
  suspended_since timestamptz,
  title text not null,
  host_label text not null,
  projects text[] not null,
  generation bigint not null,
  recorded_at timestamptz not null default statement_timestamp(),
  check ((state = 'suspended') = (suspended_since is not null))
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (session_id, person, atespace, actor_uid, state, suspended_since, title, host_label, projects,
      generation, recorded_at) on public.owner_session_records to dispatch_reader;
  end if;
end
$$;

revoke all on public.owner_session_records from public, dispatch_app;
alter table public.owner_session_records enable row level security;
create policy dispatch_row_security on public.owner_session_records to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.owner_session_records using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
