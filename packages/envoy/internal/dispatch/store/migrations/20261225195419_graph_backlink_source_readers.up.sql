-- A stored count without source-reader metadata is not reusable by a request reader.

alter table public.backlink_counts add column source_restricted boolean;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (source_restricted) on public.backlink_counts to dispatch_reader;
  end if;
end
$$;
insert into public.backlink_pending (kind, key) values ('everything', '');

