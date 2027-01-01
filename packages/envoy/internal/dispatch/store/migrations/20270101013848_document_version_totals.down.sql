-- Drops the stored readings. A build that reads the table then fails the load of every document, so
-- run this only once no process serves such a build. The next boot of a release with 20270101013848
-- makes the table again, empty, so this file deletes that row.
drop table document_version_totals;
delete from schema_migrations where version = 20270101013848;
