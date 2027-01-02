-- An event stores the logins of the people who stand behind it beside its author, and null where there are none. The column
-- has no default: the statement rewrites no event, and an earlier build writes without it.
set local lock_timeout = '3s';
alter table public.events add column "caused_by" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("caused_by") on public.events to dispatch_reader;
  end if;
end
$$;
