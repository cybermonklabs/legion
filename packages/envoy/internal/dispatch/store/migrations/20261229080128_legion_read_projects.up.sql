-- projects holds the projects of the issues that a batch of state events is about. Null says that they are not known:
-- for a whole read, for a batch with an issue whose project cannot be read, and in a row written without the column.
set local lock_timeout = '3s';

alter table public.legion_reads add column projects text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (projects) on public.legion_reads to dispatch_reader;
  end if;
end
$$;
