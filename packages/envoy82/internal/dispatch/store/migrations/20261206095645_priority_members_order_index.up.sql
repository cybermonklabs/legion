-- pgmigrate:non-transactional
-- replaces: 20261206095645_priority_members_order_index.up.sql sha256:785d3aec9ec3ba844fb68e27329900a9a21853c0b3f22eadc1fdfbf5b59e061b
-- replaces: 20261206095645_priority_members_order_index.up.sql sha256:c300bd4ff3e946be6ee21e75207732dbbf8b9dbc1287d7f6ebc56ec984826c20
-- The index a page of one priority's issue list reads: `priority_members_order` on
-- `priority_members (priority_id, <status order>, rank, created_at, issue_key) include (closed_at)`.
create index concurrently if not exists priority_members_order on priority_members (
    priority_id,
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
        else 10
    end),
    rank,
    created_at,
    issue_key
) include (closed_at);
