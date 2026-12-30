-- private_at_write says whether the event's project was private as the event was written. Null says that this is not known,
-- as in a row written without the column, or that the event belongs to no project. The column has no default: the statement
-- rewrites no event, and an earlier build writes without it.
set local lock_timeout = '3s';
alter table public.events add column "private_at_write" boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("private_at_write") on public.events to dispatch_reader;
  end if;
end
$$;
