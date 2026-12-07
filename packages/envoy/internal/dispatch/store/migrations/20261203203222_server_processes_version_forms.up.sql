-- 20261203203222_server_processes_version_forms.up.sql
-- server_process_version_forms holds one row per server process of a build that registers the
-- highest version form it reads, keyed by its instance (server_processes.instance):
-- version_forms, 2 for a process whose build reads a delta row (artifact_version_forms.text_form
-- 2) as well as a whole row (processes.VersionForms). A pass that writes delta rows reads it to
-- know when every live process in the fleet reads them. processes.admit writes the row in the same
-- statement as the process's server_processes row, and writes version_forms again where a process
-- whose heartbeat lapsed is admitted again; deregistration and prune delete both rows in one
-- statement. A live server_processes row with no row here is a process of an earlier build, which
-- reads a delta row as a file version.
--
-- Every page of Dispatch reads server_processes, so ALTER TABLE server_processes waits for ACCESS
-- EXCLUSIVE behind the previous release's readers, and the migration runner gives up after three
-- attempts: cybermonklabs/legion#7532 measured that failure and keeps its registrations in tables
-- of their own, and the census of cybermonklabs/legion#6918 refuses such a migration. So the fact
-- is a table of its own, not a column of server_processes. The table has no foreign key to
-- server_processes: adding one takes SHARE ROW EXCLUSIVE on server_processes, which waits on the
-- heartbeats. Where an earlier build deletes a server_processes row, that process's row here
-- stays, and readers ignore it, since each reads from live server_processes rows.
--
-- The release before this one never names the table: its registration writes no row here, so its
-- process reads as an earlier build. The statement creates an empty table and takes no lock on
-- server_processes or on any other existing relation, and nothing existing is refused or
-- rewritten.
create table server_process_version_forms (
  instance uuid primary key,
  version_forms integer not null
);
