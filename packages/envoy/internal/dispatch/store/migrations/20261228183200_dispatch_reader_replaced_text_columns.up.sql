-- Grants the read role the two columns of server_processes that no current migration file makes and
-- no current build reads or writes. They stand only in a database that ran an earlier text of
-- 20261202072449 or of 20261205112557: the current texts make server_process_keyword_spec_vectors
-- and server_process_excerpts_owed_by_document instead. Without the grants, a read of every column
-- of server_processes is refused there.
do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.server_processes') and attnum > 0 and not attisdropped);
  if 'excerpts_owed_by_document' = any (present) then
    grant select (excerpts_owed_by_document) on public.server_processes to dispatch_reader;
  end if;
  if 'keyword_spec_vectors' = any (present) then
    grant select (keyword_spec_vectors) on public.server_processes to dispatch_reader;
  end if;
end
$$;
