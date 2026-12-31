-- 20261231191500_version_search_vector_given.up.sql: a new version keeps the search vector that its insert gives.
--
-- An agent's edit of a large document makes the vector before it takes the document's owner lock (docs.VectorBeforeLock),
-- since one of 1 MiB takes hundreds of milliseconds. An insert that gives no vector, as each insert of an older build,
-- has it made here as before.
--
-- This replaces the function's body alone. It locks no table, and an image rollback needs nothing.
create or replace function public.artifact_versions_search() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' and new.search is not null then
    return new;
  end if;
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := search_vector('', search_document_text(new.markdown));
  return new;
end $$;
revoke all on function public.artifact_versions_search() from public;
