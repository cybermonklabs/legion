-- 20261229080204_session_history_complete.up.sql — when a session's person can be stored as a reader.
--
-- agent_sessions.person is the only person whose use of the session was recorded, and an earlier use
-- can be missing from that record. dispatch_session_reader_person is the one way from that person to
-- a stored reader. It answers nobody unless session_history_complete holds its row, the session's row
-- was made at or after complete_from, and seen_before is false.
--
-- The table stays empty here, so no session's person becomes a reader. Filling it stamps no stored
-- row again.
--
-- seen_before is true where the database held a record of the session before the session's row was
-- made. Nothing sets it back to false.
--
-- This comes before the functions that read the column, the table or the function, because the release
-- before writes messages while the migrations run. An image rollback leaves all three in place.
set local lock_timeout = '3s';

alter table public.agent_sessions add column seen_before boolean not null default false;

create table public.session_history_complete (
  singleton boolean primary key default true check (singleton),
  complete_from timestamptz not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (seen_before) on public.agent_sessions to dispatch_reader;
    grant select (singleton, complete_from) on public.session_history_complete to dispatch_reader;
  end if;
end
$$;

revoke all on public.session_history_complete from public, dispatch_app;
alter table public.session_history_complete enable row level security;
create policy dispatch_row_security on public.session_history_complete to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.session_history_complete using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));

create function public.dispatch_session_reader_person(person text, first_at timestamptz, seen_before boolean) returns text
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
  select person from public.session_history_complete
  where first_at >= complete_from and not seen_before
$$;
revoke all on function public.dispatch_session_reader_person(text, timestamptz, boolean) from public;
