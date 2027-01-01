-- document_search.search may be null: the newest version of the document stands without its search words
-- (20270101090000_document_version_words.up.sql). No search finds a null, and a search at a past time then makes the
-- words from the text. Nothing writes a null yet.
--
-- The lock is ACCESS EXCLUSIVE and the change is one of the catalog alone, which reads and writes no row.
set local lock_timeout = '500ms';
alter table public.document_search alter column search drop not null;
