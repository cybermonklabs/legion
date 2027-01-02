-- pgmigrate:non-transactional
-- Serves a search at a past time for words in quotes, or for a word with a hyphen: it brings the comments, asks and
-- messages that hold each pair of neighbouring words of the phrase, and every issue (word_pairs). The index of the single
-- words brings every text that holds them anywhere, and the search then opens each of those to look where they stand.
--
-- A search asks this index only once it is built, and until then reads as it does without it, with the same answer. On a
-- large table the run records the build as owed, and the background job of a process whose roles include `worker` makes
-- it (store/background-index-builds.md).
--
-- Keep fastupdate off. With it on, new entries wait in a queue, and the write that finds the queue full moves all of them
-- into the index before it returns.
create index concurrently if not exists search_text_versions_word_pairs on public.search_text_versions
    using gin (public.word_pairs(search, kind)) with (fastupdate = off);
