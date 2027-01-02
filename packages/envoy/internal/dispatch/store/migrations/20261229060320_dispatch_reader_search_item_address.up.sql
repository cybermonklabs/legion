-- Search's keyword read names each item by its row address, search_items.ctid. PostgreSQL checks a
-- system column's privilege as any other column's, so without this grant a member of the read role
-- cannot run EXPLAIN on that read.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ctid) on public.search_items to dispatch_reader;
  end if;
end
$$;
