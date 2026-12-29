-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:834613b9af6276ef128b73659e9ed282ffeb57f6cdfcc52e5e085f2174f73793
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:2457a177c3e7f00adcac1f3c44270bab3cdec01f09d53ea675e8abe63b8a37f6
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:baa637a72e13f4138d0bc740a18c07713eba2480e269048350ff8dd6ebba8c0f
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:8bd4f0304975105fcd56185c51141414fde72491b5548521873d16db19f0fee8
create or replace function artifact_versions_document_search() returns trigger language plpgsql as $$
begin
  insert into document_search (artifact_id, number, created_at, search)
  values (new.artifact_id, new.number, new.created_at, new.search)
  on conflict (artifact_id) do update
     set number = excluded.number, created_at = excluded.created_at, search = excluded.search
   where excluded.number >= document_search.number;
  return null;
end;
$$;
create trigger artifact_versions_document_search after insert or update of markdown, search on artifact_versions
  for each row when (new.markdown is not null) execute function artifact_versions_document_search();
