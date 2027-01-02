-- 20261229073128_doc_room_state_owner.up.sql
--
-- owner is the server process that may replace a document's stored history (compact, prune or
-- rebuild it), null while no process may. owner_fence rises by one each time a process takes the
-- document, so a process that lost it holds a number the row no longer has. A take, a give-up and
-- each write that replaces the history lock the row; an append leaves both columns as they stand.
--
-- No backfill: a row with no owner is one the next process that needs it takes.
--
-- ACCESS EXCLUSIVE on doc_room_state for a catalog-only change. Existing transactions can delay
-- the lock and queue later readers and writers; the runner bounds each lock wait. The release
-- before this one names its columns in each insert and update, so it serves beside this one,
-- leaves both columns alone, and compacts, prunes and rebuilds without reading them.
--
-- dispatch_reader reads both columns, since neither holds a credential: a process id names a
-- running server and opens nothing.
alter table doc_room_state
  add column owner uuid,
  add column owner_fence bigint not null default 0;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (owner, owner_fence) on public.doc_room_state to dispatch_reader;
  end if;
end
$$;
