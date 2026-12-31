-- 20261229080304_server_process_session_recording.up.sql
-- server_process_session_recording holds one row per server process of a build that records each
-- use of an agent session in agent_sessions, keyed by its instance (server_processes.instance).
-- session_recording is 1 in this build (processes.SessionRecording).
--
-- The key fill gives a row to each session that wrote before its uses were recorded. It may start
-- on a database that holds rows only once every row of server_processes has its row at 1 here:
-- beside a process of an earlier build, which writes no row here, a session can still start whose
-- use nobody records.
--
-- processes.admit writes the row in the statement that writes the server_processes row, and
-- deregistration and the prune delete it in the statement that deletes that row. The table has no
-- foreign key, no default and no backfill, so this migration reads and locks no table that stands
-- today. An image rollback leaves the table in place.
create table public.server_process_session_recording (
  instance uuid primary key,
  session_recording bigint not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (instance, session_recording) on public.server_process_session_recording to dispatch_reader;
  end if;
end
$$;
