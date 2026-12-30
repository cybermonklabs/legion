-- The rollback an operator runs by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to
-- run inside one, and no runner applies a rollback script. Only the filtered count pass reads the
-- index, and it proves no count while the index is missing, so it can be dropped with any release
-- serving. It leaves the migration's version row, so no boot builds the index again; the forward
-- migration's statement, run by hand, does.
drop index concurrently if exists issues_project_status;
