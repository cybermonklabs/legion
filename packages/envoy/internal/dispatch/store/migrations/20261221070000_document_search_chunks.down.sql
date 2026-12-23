-- 20261221070000_document_search_chunks.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261221070000 serving. Once the document family's cutover (search_chunk_cutover.cut_at) is set, a
-- version insert writes no document_search row, so that table holds each document at its version at
-- the cutover, which the release before reads as the document's newest. So past the cutover run
-- envoy-dispatch document-search-rebuild first: it rebuilds document_search from each document's
-- newest version online and clears the cutover. Before the cutover every save still wrote
-- document_search, and an image rollback alone is enough.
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

drop trigger search_chunk_state_queue on search_chunk_state;
drop function search_chunk_state_queue();
drop view document_search_current;
drop function search_chunk_words(tsquery);
drop function search_chunk_swap(text, text);
drop function search_chunk_pass(text, text, integer);
drop function search_chunk_plan(tsvector, integer);
drop function search_chunk_source(text, text, integer);
drop function search_chunk_bucket(text, integer);
drop function search_chunk_buckets(integer, integer);
drop table server_process_search_chunks;
drop table search_chunk_cutover;
drop table search_chunk_state;
drop table search_chunks;
drop table search_chunk_builds;
drop table search_chunk_owed;
drop table if exists document_search_rebuild;
