-- 20261220224510_document_search_chunks.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261220224510 serving. Once the cutover (document_search_cutover.cut_at) is set, a version insert
-- writes no document_search row, so that table holds each document at its version at the cutover,
-- which the release before reads as the document's newest. So past the cutover run envoy-dispatch
-- document-search-rebuild first: it rebuilds document_search from each document's newest version
-- online and clears the cutover. Before the cutover every save still wrote document_search, and an
-- image rollback alone is enough.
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

drop trigger document_search_state_queue on document_search_state;
drop function document_search_state_queue();
drop view document_search_current;
drop function document_search_words(tsquery);
drop function document_search_swap(uuid);
drop function document_search_chunk_pass(uuid, integer);
drop function document_search_plan(uuid, integer, integer);
drop function document_search_bucket(text, integer);
drop function document_search_buckets(integer, integer);
drop table server_process_document_search_chunks;
drop table document_search_cutover;
drop table document_search_state;
drop table document_search_chunks;
drop table document_search_builds;
drop table document_search_owed;
drop table if exists document_search_rebuild;
