-- 20261228093000_key_fills_unsourced.up.sql — how many links the key fill leaves without their source.
--
-- unsourced counts, for refs, priority_tuples and graph_tuples, the rows whose source the fill did not find. It is null
-- for a table whose fill counts none, and for a fill that ended before this column.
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
