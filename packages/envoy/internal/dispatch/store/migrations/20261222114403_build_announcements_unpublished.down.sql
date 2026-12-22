-- The rollback an operator runs by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to
-- run inside one, and no runner applies a rollback script. Nothing depends on the index, so it can
-- be dropped with any release serving, whose announcer then reads the same rows without it. It
-- leaves the migration's version row, so no boot builds the index again;
-- 20261222114403_build_announcements_unpublished.up.sql's statement, run by hand, does.
drop index concurrently if exists server_build_announcements_unpublished;
