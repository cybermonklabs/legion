-- 20261229080302_key_fill_control.up.sql — whether an operator holds the background key fill paused, its pace,
-- and how long it is watched.
--
-- key_fill_control holds one row. The server's background key fill reads it before each batch. It
-- starts none while paused is true or once watched_until has passed. After the batch it sleeps
-- until the batch took no more than the share duty of the time, and the cluster wrote no more than
-- wal_bytes_per_second of write-ahead log. An operator starts the fill, pauses it and changes its
-- pace, each with one update that holds from the next batch.
--
-- A server writes the row where the fill stops itself: a batch would have changed more than keys and
-- was rolled back, or a step fails at every try. The server then sets paused and writes the reason
-- into stopped_because. The row takes no paused =
-- false while a reason stands. `envoy-dispatch key-fill clear-stop` clears it, and last_repair keeps
-- the last stop with what was repaired.
--
-- A batch of the fill, and a step of a session tuple worker while everything is public, writes the row
-- too: rest_until is when the next one by anybody but rest_by may begin, so that the runner of the
-- migrations finds its key free in between. waits_for says 'a migration' while the runner has it.
--
-- A program that watches the fill moves watched_until on, so a fill that nobody watches any more
-- stops. An empty one asks for no watch. store.KeyFillsDone answers false while paused is true and
-- does not look at watched_until, because the watch ends with the fill. first_started_at and
-- size_at_first_start, in bytes, are for that program alone, which counts the database's growth from
-- the first start. So is graph_tuples_paused_at: when the fill first stood paused with graph_tuples
-- begun. The program sets it once and never empties or moves it, so that it pauses before that table
-- no second time after somebody let the table go on.
-- go_on is the last resume number that the watcher consumed, so replacing the watcher cannot
-- reuse an earlier request to lift a later pause. The server neither reads nor changes it.
--
-- The row is made here, once, so no restart or later release changes what the operator chose. It
-- starts paused where projects, issues, events or agent_sessions holds a row, since the fill then has
-- a stored database to rewrite, and not paused on a new database. Those four say which it is because
-- no migration writes a row of its own to them; the migrations do write rows to graph_nodes and
-- graph_tuples on every new database.
--
-- This makes a new table. It reads four tables, each up to its first row, and changes none, and the
-- release before names the new one nowhere, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create table public.key_fill_control (
  singleton boolean primary key default true check (singleton),
  paused boolean not null,
  duty double precision not null default 0.25 check (duty between 0.001 and 1),
  wal_bytes_per_second bigint not null default 2097152 check (wal_bytes_per_second > 0),
  watched_until timestamptz,
  first_started_at timestamptz,
  size_at_first_start bigint,
  graph_tuples_paused_at timestamptz,
  go_on integer not null default 0,
  stopped_because text,
  last_repair text,
  waits_for text,
  rest_until timestamptz,
  rest_by text,
  constraint key_fill_control_stop_stays_paused check (paused or stopped_because is null)
);

insert into public.key_fill_control (paused)
select exists (select from public.projects)
  or exists (select from public.issues)
  or exists (select from public.events)
  or exists (select from public.agent_sessions);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, paused, duty, wal_bytes_per_second, watched_until, first_started_at, size_at_first_start,
        graph_tuples_paused_at, go_on, stopped_because, last_repair, waits_for, rest_until, rest_by)
      on public.key_fill_control to dispatch_reader;
  end if;
end
$$;

revoke all on public.key_fill_control from public, dispatch_app;
alter table public.key_fill_control enable row level security;
create policy dispatch_row_security on public.key_fill_control to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.key_fill_control using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
