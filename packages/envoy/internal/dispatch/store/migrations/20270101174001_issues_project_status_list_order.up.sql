-- pgmigrate:non-transactional
-- 20270101174001_issues_project_status_list_order.up.sql
--
-- The index behind a page of one project's issues by status (GET /api/v2/projects/{key}/issues): the
-- columns and the include columns of issues_project_list_order (20261204123441), and key in the C collation
-- as in issues_status_list_order (20270101174000).
--
-- issues_project_list_order stays, and this index is built `concurrently`, and owed on a large table, for
-- the reasons that 20270101174000 gives.
create index concurrently if not exists issues_project_status_list_order on issues (
    project_key,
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
) include (status, parent_key);
