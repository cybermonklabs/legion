-- pgmigrate:non-transactional
-- 20261231143502_session_reached_projects_session_bytes.up.sql
--
-- The index behind the read of which agents of a list a caller sees (access.RosterSessionsSQL): the
-- private projects that each of the sessions reached.
-- It compares ids by their bytes. A comparison by the database's collation is slower, and that read
-- makes several for each of its ids.
--
-- Without this index the read reads the whole table and compares each row with each id, so it stays
-- right but is slow. On a database whose table is larger than the run builds in place, the run
-- records the build as owed, and the background job of a process whose roles include `worker` builds
-- it once the process serves (store/background-index-builds.md).
--
-- It is built `concurrently`, outside the runner's transaction, so no write of the table waits.
create index concurrently if not exists session_reached_projects_session_bytes
    on public.session_reached_projects ((session_id collate "C"), project_key);
