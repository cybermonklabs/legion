-- The rollback an operator runs by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to
-- run inside one, and no runner applies a rollback script. Only the filtered count pass reads the
-- index, and it proves no count while the index is missing, so no search fails without it. Run it
-- once every process whose roles include worker runs a release before this migration: while its
-- version row stands, a worker of a release that holds the migration builds the index again within
-- about a minute. The earlier release's overdue check then reports the index until its row in
-- index_build_declarations is deleted.
drop index concurrently if exists issues_project_status;
