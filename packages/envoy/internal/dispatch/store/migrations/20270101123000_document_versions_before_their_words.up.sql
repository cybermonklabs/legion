-- A save stores a document version without its search words, and the builders of the worker processes make them after it
-- (Store.FillVersionWords). Most of the time of storing a large version goes into its words.
--
-- Where too much text waits for its words, or waits for too long (document_version_words_may_wait), a save makes the
-- words of its version itself, so a step that is stopped or too slow costs slower saves, and a search at a past time has
-- little text to make words from: less than 3 MB, and the version of each save that came while that was so.
--
-- Every build that can serve beside this one, and the one before it, makes missing words in a search at a past time. Do
-- not go back to a build without 20270101120000_document_version_words: its searches at a past time would miss the
-- versions that stand without words, and it would never make them.
--
-- document_version_words_may_wait only reads, so a parallel worker may run it. Without the label PostgreSQL plans every
-- statement that asks it without workers.
--
-- The file replaces one function and labels another, so it locks no table.
create or replace function public.artifact_versions_search() returns trigger
language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  if tg_op = 'INSERT' and new.mime is null and public.document_version_words_may_wait() then
    new.search := null;
    return new;
  end if;
  new.search := public.document_version_words(new.markdown);
  return new;
end $$;

alter function public.document_version_words_may_wait() parallel safe;
