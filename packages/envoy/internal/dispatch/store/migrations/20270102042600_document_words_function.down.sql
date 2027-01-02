-- 20270102031700_document_words_function.down.sql: run it by hand once no process serves a build whose search at a past
-- time calls dispatch_document_words.
-- Locks: ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
drop function public.dispatch_document_words(text[], tsquery, text[], tsquery, text, timestamptz);
delete from public.schema_migrations where version = 20270102031700;
