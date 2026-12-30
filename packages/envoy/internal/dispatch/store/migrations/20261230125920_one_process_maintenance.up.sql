-- 20261230125920_one_process_maintenance.up.sql
--
-- Every session in the database this migration runs in, of every login, starts with
-- max_parallel_maintenance_workers = 0, so that an index build, a REINDEX, a CLUSTER or a VACUUM
-- FULL there runs in one process, unless the session sets another value itself.
-- pg_textsearch 1.5.1 can leave rows out of a keyword index that several processes build over a
-- table whose rows were updated in place (HOT). The runner's own builds (pgmigrate's
-- indexBuildSettings) and the commands in internal/dispatch/store/README.md set 0 in their
-- sessions already; this default covers a build that sets nothing, such as one typed by hand.
-- A VACUUM there also cleans its indexes in one process, since this setting caps its PARALLEL
-- workers. A build that wants more processes sets its own value in its session.
--
-- The setting is the database's (alter database … set), not a role's: it holds for each login in
-- this database and for none in another database of the same server. A login's own setting for this
-- name, in this database or in all, takes precedence over it, and so does a session's SET. The DO
-- block reads the name when it runs (current_database()) and quotes it with format's %I, so the
-- file names no database. Changing a database's settings needs its owner's rights: the server's
-- role has them as the owner, or as a member of the owner's role, as each built-in login of Cloud SQL
-- is of cloudsqlsuperuser, which owns a database made through Cloud SQL's API
-- (TestEveryLoginStartsWithOneProcessForMaintenance).
--
-- A setting reaches the sessions that start after it; a session open before it keeps its value
-- until it ends. A copy made with create database … template, or a restore of a dump made without
-- --create, keeps no setting of the database.
--
-- The way back is the .down.sql beside this file, run by hand as the same role in the same
-- database. A rollback of the image alone leaves the setting.
do $$
begin
	execute format('alter database %I set max_parallel_maintenance_workers = 0', current_database());
end
$$;
