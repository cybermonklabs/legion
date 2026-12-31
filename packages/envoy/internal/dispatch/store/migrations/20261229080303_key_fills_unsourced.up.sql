-- 20261229080303_key_fills_unsourced.up.sql — how many rows the key fill leaves without their source.
--
-- unsourced counts the rows of the table that the fill marked because the row that they take their keys from is not
-- there. Once something is hidden, only a reader who sees every project reads such a link, and nobody reads such a row
-- that holds words. A row that took its mark over from its source is not counted. The number is for the whole table once
-- done_at is set, and until then for the blocks that the running walk has passed. A table that takes keys from one which is
-- filled after it has no number until that later step has ended. It is null for a table whose fill counts none, and for a
-- fill that ended before this column.
--
-- A row that still has no keys at the end counts too: it names a source that nothing knows yet.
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
