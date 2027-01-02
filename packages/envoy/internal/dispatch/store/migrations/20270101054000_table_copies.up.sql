-- 20270101054000_table_copies.up.sql — how far each one-time copy of an old table into a new one is.
--
-- A release that moves rows into another table copies them while both tables are written: triggers
-- take each new write over, and a background job copies the rows from before the triggers, then
-- compares the two tables. These two tables hold what every such job has to remember, so that no
-- copy brings tables of its own.
--
-- table_copies has one row for each copy. Its migration adds the row before it makes a trigger, and
-- the row stays as long as a trigger of the copy can mark an item: without the row, the foreign key of
-- table_copy_open refuses that save. place is where the copy or the comparison goes on. compared_at is
-- the end of the last comparison that began at the first row, reached the last one and found no
-- difference. proved_at is for a copy whose next release asks for a proof before it drops the old
-- table. A job locks only its own row, with `for no key update`, which leaves room for the key check of
-- an insert into the other table.
--
-- table_copy_open has one row for each item that is not right in the new table yet: one whose copy
-- failed, one to copy again, and one that the comparison found different. detail holds the names of
-- columns and the code of an error, and no word of a text: no project stands beside it, so nothing
-- could say who may read one.
--
-- Both tables are new, and the release before names neither, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create table public.table_copies (
  copy text primary key,
  place jsonb not null default '{}',
  copy_started_at timestamptz,
  copied_at timestamptz,
  compare_started_at timestamptz,
  compared_at timestamptz,
  proved_at timestamptz,
  counts jsonb not null default '{}'
);

create table public.table_copy_open (
  copy text not null references public.table_copies,
  kind text not null,
  id text not null,
  why text not null check (why in ('failed', 'to_build', 'differs')),
  detail text not null,
  at timestamptz not null default now(),
  primary key (copy, kind, id)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (copy, place, copy_started_at, copied_at, compare_started_at, compared_at, proved_at, counts)
      on public.table_copies to dispatch_reader;
    grant select (copy, kind, id, why, detail, at) on public.table_copy_open to dispatch_reader;
  end if;
end
$$;

revoke all on public.table_copies, public.table_copy_open from public, dispatch_app;
alter table public.table_copies enable row level security;
create policy dispatch_row_security on public.table_copies to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.table_copies using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
alter table public.table_copy_open enable row level security;
create policy dispatch_row_security on public.table_copy_open to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.table_copy_open using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
