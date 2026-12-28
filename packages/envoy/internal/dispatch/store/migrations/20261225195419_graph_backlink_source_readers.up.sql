-- A stored count that does not say whether a request may read every source of it is not reusable by a request reader.
set local lock_timeout = '3s';

alter table public.backlink_counts add column source_restricted boolean;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (source_restricted) on public.backlink_counts to dispatch_reader;
  end if;
end
$$;
insert into public.backlink_pending (kind, key) values ('everything', '');
