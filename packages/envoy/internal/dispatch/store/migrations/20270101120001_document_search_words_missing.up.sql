-- document_search.search may be null: the newest version of the document stands without its search words
-- (20270101120000_document_version_words.up.sql). No search finds a null, and a search at a past time then makes the
-- words from the text.
--
-- Nothing writes a null yet: the release that first does so comes after the one with this file, so no server of a release
-- before this one meets a null. Such a server would read it without an error, as a document that has no words.
--
-- The lock is ACCESS EXCLUSIVE and the change is one of the catalog alone, which reads and writes no row.
set local lock_timeout = '500ms';
-- squawk-ignore ban-drop-not-null
alter table public.document_search alter column search drop not null;
