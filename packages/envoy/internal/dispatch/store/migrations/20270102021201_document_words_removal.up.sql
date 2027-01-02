-- The removal of a document deletes its versions first. After that nobody finds its rows in document_words, because they
-- are found by the words, which are gone. So this trigger deletes the rows with the version that they were made
-- from, also for a server of the release before, which knows nothing of them.
--
-- It waits for the document's own lock first (document-words in store/advisorystore). A step that stores rows holds that
-- lock until it commits, and rows that it wrote after this delete would belong to no document. The step only tries the
-- lock and then waits for the document's row in document_search alone, which a removal writes after this trigger, so the
-- two never wait for each other.
--
-- It takes the rows out of use in document_search as well: where the newest version of a document goes and the document
-- stays, a search takes its stored words again.
--
-- A second trigger runs it where the stored words of a version change, because the rows are found by the words that they
-- were made from. A row that nobody finds would stay under the number that the document keeps, and a search would find the
-- document by a word that it no longer has. That trigger names markdown, because artifact_versions_search makes the new
-- words of a changed text before the update. Its name sorts before artifact_versions_document_search, so that the change
-- waits for the document's lock before it locks the document's row in document_search.
--
-- It runs as its owner, because a request may not touch document_words and a row policy can hide the document from it.
set local lock_timeout = '500ms';

create function public.document_words_remove() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  removed integer;
begin
  perform pg_advisory_xact_lock(1464816196, hashtext(old.artifact_id::text));
  select d.words_no into removed from document_search d where d.artifact_id = old.artifact_id and d.words_version = old.number;
  if found then
    delete from document_words w using unnest(artifact_version_search(old.search)) u where w.no / 16 = removed / 16 and w.word = u.lexeme collate "C" and w.no = removed;
    update document_search d set words_no = null, words_version = null where d.artifact_id = old.artifact_id;
  end if;
  return old;
end $$;
revoke execute on function public.document_words_remove() from public;

create trigger artifact_versions_document_words before delete on public.artifact_versions
  for each row when (old.mime is null) execute function public.document_words_remove();
create trigger artifact_versions_changed_words after update of markdown, search on public.artifact_versions
  for each row when (old.search is not null and old.search is distinct from new.search) execute function public.document_words_remove();
