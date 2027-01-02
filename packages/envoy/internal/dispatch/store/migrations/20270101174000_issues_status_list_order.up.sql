-- pgmigrate:non-transactional
-- 20270101174000_issues_status_list_order.up.sql
--
-- The index behind a page of every project's issues by status (GET /api/v2/issues): the columns and the
-- include columns of issues_list_order (20261204123440), and key in the C collation. The page that
-- follows another starts behind the last issue of that page, and Go compares the places of two issues by
-- their bytes, so the order of the list ends with key in the C collation. PostgreSQL holds that for another
-- order than the one of issues_list_order, whose key is in the collation of the database, and would sort
-- again what it reads there.
--
-- issues_list_order stays, because the list of /api/v1 and the release before this one read in its order.
--
-- It covers no column that the event append writes, as issues_list_order covers none, so Postgres can still
-- make that update heap-only. An insert, and a change of an issue's status, rank or parent, writes one
-- entry into it.
--
-- On a database whose issues are larger than the run builds in place, the run records the build as owed, and
-- the background job of a process whose roles include `worker` builds it once the process serves
-- (store/background-index-builds.md). Until then the page is sorted, and its answer is the same.
--
-- It is built `concurrently`, outside the runner's transaction, because every issue write writes issues: a
-- concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on.
create index concurrently if not exists issues_status_list_order on issues (
    (case status
        when 'triage' then 1
        when 'icebox' then 2
        when 'backlog' then 3
        when 'todo' then 4
        when 'in_progress' then 5
        when 'testing' then 6
        when 'needs_review' then 7
        when 'retro' then 8
        when 'done' then 9
    end),
    rank, created_at, key collate "C"
) include (project_key, status, parent_key);
