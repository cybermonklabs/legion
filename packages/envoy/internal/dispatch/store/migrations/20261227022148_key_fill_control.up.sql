-- 20261227022148_key_fill_control.up.sql — whether an operator holds the background key fill paused.
--
-- key_fill_control holds one row. The server's background key fill reads paused before each batch
-- and starts none while it is true, and store.KeyFillsDone answers false. No server writes the row:
-- an operator starts the fill, and pauses it again, with one update of paused.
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
  paused boolean not null
);

insert into public.key_fill_control (paused)
select exists (select from public.projects)
  or exists (select from public.issues)
  or exists (select from public.events)
  or exists (select from public.agent_sessions);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, paused) on public.key_fill_control to dispatch_reader;
  end if;
end
$$;

revoke all on public.key_fill_control from public, dispatch_app;
alter table public.key_fill_control enable row level security;
create policy dispatch_row_security on public.key_fill_control to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.key_fill_control using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
