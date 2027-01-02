-- Record the original approval recipient outside the event payload that earlier servers and bus publishers read.
-- Earlier writers leave the column null, and the migration rewrites no existing rows.
set local lock_timeout = '3s';
alter table public.events add column approval_recipient text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (approval_recipient) on public.events to dispatch_reader;
  end if;
end;
$$;
