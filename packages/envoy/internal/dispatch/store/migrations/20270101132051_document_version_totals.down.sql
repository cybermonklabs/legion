-- Drops the stored readings. A build that reads the table then fails each edit of a document that no
-- room holds, so run this only once no process serves such a build. The next boot of a release with
-- 20270101132051 makes the table again, empty, so this file deletes that row.
drop table document_version_totals;
delete from schema_migrations where version = 20270101132051;
