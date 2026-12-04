-- 20261202205755_role_statement_timeout.up.sql
--
-- The role this migration runs as, the server's role, gets a default statement_timeout of 30 s in
-- the database it runs in, so every session of that role there, of every process (the server, its
-- one-off tasks, the census), starts with it. Without it no statement of that role had a bound
-- unless its own transaction set one: a statement that ran or waited past what any caller needs
-- held its connection for as long as it ran. Under it a statement that runs or waits past 30 s is
-- ended with SQLSTATE 57014 and fails its caller. A path that needs longer sets its own bound in
-- its transaction (store.StatementTimeoutSetting), as search and the census do, and a migration
-- that needs longer declares one on a line of its own before its first statement
-- (-- pgmigrate:statement-timeout <Go duration>, pgmigrate.Migration.StatementTimeout).
--
-- The setting is the role's in this database (alter role … in database … set), not the role's in
-- every database: production's role logs in to this database alone, while a test server's one
-- login serves every test database and the broker's tests, which a setting of the role everywhere
-- would reach. The DO block reads both names when it runs (current_user, current_database()) and
-- quotes them with format's %I, so the file names no role and no database. A role may give itself
-- a default without superuser or createrole, so production's role applies this as itself
-- (TestTheRoleDefaultMigrationAppliesAsTheRoleItself).
--
-- A setting reaches the sessions that start after it: the boot that applies this migration keeps
-- serving on the connections it opened before, with no bound, until pgx closes them at the end of
-- their lifetime, and every session after them starts at 30 s. store.RoleStatementTimeout holds
-- the same value, which storetest gives each database it makes, since a copy of a database keeps
-- none of its role settings, and
-- TestTheServersRoleStartsEverySessionAtAThirtySecondStatementTimeout holds the two equal.
--
-- The DO block stops the census's catalog reads for this migration and for every later migration
-- pending in the same deploy, and takes their exemptions (the census file beside this one says
-- what that costs).
--
-- The way back is the .down.sql beside this file, run by hand as the same role in the same
-- database. A rollback of the image alone leaves the setting, and the release before this one then
-- serves under it too.
do $$
begin
	execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');
end
$$;
