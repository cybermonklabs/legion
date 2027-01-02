-- 20270102110601_document_words_removal.down.sql: run it by hand before 20270102110600_document_words.down.sql, once no
-- process serves a build that stores the words of a document in rows. A document that is removed or changed while the
-- table stands without these triggers leaves its rows there.
-- Locks: ACCESS EXCLUSIVE on artifact_versions, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
drop trigger artifact_versions_document_words on public.artifact_versions;
drop trigger artifact_versions_changed_words on public.artifact_versions;
drop function public.document_words_remove();
delete from public.schema_migrations where version = 20270102110601;
