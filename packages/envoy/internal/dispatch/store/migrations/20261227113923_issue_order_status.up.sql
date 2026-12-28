-- pgmigrate:non-transactional
-- Read the next list page without sorting the earlier rows.
create index concurrently if not exists issue_order_status
    on issue_resolved ((case status when 'triage' then 1 when 'icebox' then 2 when 'backlog' then 3 when 'todo' then 4 when 'in_progress' then 5 when 'testing' then 6 when 'needs_review' then 7 when 'retro' then 8 when 'done' then 9 end), (coalesce(priority, 4)), rank, created_at, issue_key collate "C");
