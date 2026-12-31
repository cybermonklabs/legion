-- 20261231024500_issue_search_from_version_vector.up.sql: an issue takes the search vector that the version of its
-- document already has.
--
-- artifact_versions_search has just made that vector from the same text, and for a document of 1 MiB one takes hundreds
-- of milliseconds under the document's owner lock. issue_search_vector still makes the vector in two cases: a version
-- without text stands above this one, or the title and the text together pass the size that PostgreSQL allows, where it
-- cuts the text shorter than the version's own vector does.
--
-- This replaces the function's body alone. It locks no table, and an image rollback needs nothing.
create or replace function public.artifact_versions_issues_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if not found or exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
      and (v.markdown is not null
           or exists (select 1 from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null))
  ) then
    return null;
  end if;
  if not exists (select 1 from artifact_versions v where v.artifact_id = new.artifact_id and v.number > new.number) then
    begin
      update issues
         set search = setweight(search_vector(search_text(key), search_text(title)), 'A') || setweight(new.search, 'C')
       where key = v_key;
      return null;
    exception when program_limit_exceeded then
      null;
    end;
  end if;
  update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
   where key = v_key;
  return null;
end $$;
revoke all on function public.artifact_versions_issues_search() from public;
