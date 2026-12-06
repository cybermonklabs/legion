-- 20261206134926_server_process_excerpts_owed_by_document.up.sql
-- Creates server_process_excerpts_owed_by_document (described in 20261205112557) for databases
-- that ran the replaced text of 20261205112557, which added
-- server_processes.excerpts_owed_by_document instead of this table. On databases that ran the
-- current 20261205112557, the table already exists and this statement does nothing.
--
-- The table starts empty with no backfill from server_processes.excerpts_owed_by_document. A
-- process of a build using that column has no row here, so this build counts it as an earlier
-- build, and that build counts this one (whose column is null) as an earlier build. Both then also
-- set each mention row null beside the other. The statement reads no row and takes no lock on
-- server_processes or any other existing table.
create table if not exists server_process_excerpts_owed_by_document (
  instance uuid primary key
);
