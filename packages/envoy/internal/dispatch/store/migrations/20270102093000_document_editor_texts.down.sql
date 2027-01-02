-- Drops what the document editor's code has said of the texts of documents. A build that writes documents
-- with that code then fails each write of a version with a long text, so run this only once no process
-- serves such a build. The next boot of a release with 20270102093000 makes the table again, empty, so
-- this file deletes that row.
drop table document_editor_texts;
delete from schema_migrations where version = 20270102093000;
