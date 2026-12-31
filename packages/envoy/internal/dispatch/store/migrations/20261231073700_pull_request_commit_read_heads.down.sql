-- Drops the marks of the pull requests known only from a result's commit read. A build that reads
-- the table then fails its launches and reports, so run this only once no process serves such a
-- build. The next boot of a release with 20261231073700 makes the table again, empty, so this file
-- deletes that row.
drop table pull_request_commit_read_heads;
delete from schema_migrations where version = 20261231073700;
