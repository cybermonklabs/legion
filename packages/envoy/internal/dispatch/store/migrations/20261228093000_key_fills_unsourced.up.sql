-- 20261228093000_key_fills_unsourced.up.sql — how many rows the key fill leaves without their source.
--
-- unsourced counts the rows of the table that nobody reads once something is hidden, because a row that they take their
-- keys from is not there. It counts the whole table once done_at is set, and until then the blocks that the running walk
-- has passed. It is null for a step that gives no such key, and for a fill that ended before this column.
--
-- Both statements change the catalog alone, and the release before names the column nowhere, so a rollback is an image
-- rollback.
set local lock_timeout = '500ms';

alter table public.key_fills add column unsourced bigint;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (unsourced) on public.key_fills to dispatch_reader;
  end if;
end
$$;
