-- This file leaves the migration's row in schema_migrations. So the next deploy skips the migration, and each save goes on
-- making the words of its own version until somebody deletes that row.
create or replace function public.artifact_versions_search() returns trigger
language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := public.document_version_words(new.markdown);
  return new;
end $$;

create or replace function public.document_version_words_may_wait() returns boolean
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select coalesce(sum(octet_length(v.markdown)), 0) < 3 * 1024 * 1024
         and coalesce(min(v.created_at) > statement_timestamp() - interval '5 seconds', true)
    from public.artifact_versions v
   where v.search is null and v.mime is null
$$;
