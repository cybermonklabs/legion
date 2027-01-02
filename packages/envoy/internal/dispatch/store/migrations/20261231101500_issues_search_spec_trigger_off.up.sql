-- 20261231101500_issues_search_spec_trigger_off.up.sql — a new version of an issue's primary document
-- no longer builds issues.search.
--
-- artifact_versions_issues_search built the words of the issue's whole document again inside each
-- write of a version, so the writer waited longer the longer its document was. Search, the near-copy
-- gate and the search_items worker make those words themselves, from the issue's key, its title and
-- the newest version (issue_search_vector over issue_embedding_spec). The issues_search trigger stays,
-- so issues.search holds the document as it was at the issue's last insert, new key or new title.
--
-- A release that reads issues.search for its searches must not serve on this schema: it finds no
-- version of a primary document written since. The down file is the way back to such a release.
--
-- The trigger stays and calls a function that does nothing, because a function body takes no lock on
-- artifact_versions. drop trigger takes ACCESS EXCLUSIVE on it, and disable trigger SHARE ROW
-- EXCLUSIVE: each waits for every version write in flight and holds back every later one. The
-- migration that drops issues.search drops the trigger and the function.
create or replace function artifact_versions_issues_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;
