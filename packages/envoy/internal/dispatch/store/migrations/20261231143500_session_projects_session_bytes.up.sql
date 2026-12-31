-- pgmigrate:non-transactional
-- 20261231143500_session_projects_session_bytes.up.sql
--
-- The index behind the read of which agents of a list a caller sees (access.RosterSessionsSQL):
-- the projects that each of the sessions wrote in. 20261231143501 and 20261231143502 build its two
-- others.
-- They hold the ids by their bytes. The database's collation makes each comparison slower, and that
-- read makes several for each id of a list that can hold tens of thousands.
--
-- They go out one release before the form of that read that compares by bytes, which needs them:
-- without them that form compares each row of a table with each id of the list. No read uses them
-- yet. On a database whose table is larger than the run builds in place, or where the small builds
-- have used up the time that the step gives them, the run records the build as owed, and the
-- background job of a process whose roles include `worker` builds it once the process serves
-- (store/background-index-builds.md).
--
-- It is built `concurrently`, outside the runner's transaction, so no write of the table waits.
create index concurrently if not exists session_projects_session_bytes
    on public.session_projects (session_id collate "C", project_key);
