-- 20270102021200_document_words.down.sql: run it by hand after 20270102021201_document_words_removal.down.sql, once no
-- process serves a build that stores the words of a document in rows.
-- Locks: ACCESS EXCLUSIVE on document_words and document_search, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
drop function public.dispatch_document_words(text[]);
drop table public.document_words;
drop sequence public.document_words_no;
alter table public.document_search drop column words_no, drop column words_version;
delete from public.schema_migrations where version = 20270102021200;
