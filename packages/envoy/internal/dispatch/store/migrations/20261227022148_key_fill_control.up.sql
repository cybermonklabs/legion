-- 20261227022148_key_fill_control.up.sql — whether an operator holds the background key fill paused, its pace,
-- and how long it is watched.
--
-- key_fill_control holds one row. The server's background key fill reads it before each batch. It
-- starts none while paused is true or once watched_until has passed. After the batch it sleeps
-- until the batch took no more than the share duty of the time, and the cluster wrote no more than
-- wal_bytes_per_second of write-ahead log. No server writes the row: an operator starts the fill,
-- pauses it and changes its pace, each with one update that holds from the next batch.
--
-- A program that watches the fill moves watched_until on, so a fill that nobody watches any more
-- stops. An empty one asks for no watch. store.KeyFillsDone answers false while paused is true and
-- does not look at watched_until, because the watch ends with the fill. first_started_at and
-- size_at_first_start, in bytes, are for that program alone, which counts the database's growth from
-- the first start.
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
  size_at_first_start bigint
);

insert into public.key_fill_control (paused)
select exists (select from public.projects)
  or exists (select from public.issues)
  or exists (select from public.events)
  or exists (select from public.agent_sessions);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, paused, duty, wal_bytes_per_second, watched_until, first_started_at, size_at_first_start)
      on public.key_fill_control to dispatch_reader;
  end if;
end
$$;

revoke all on public.key_fill_control from public, dispatch_app;
alter table public.key_fill_control enable row level security;
create policy dispatch_row_security on public.key_fill_control to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.key_fill_control using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
