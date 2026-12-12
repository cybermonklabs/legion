-- pgmigrate:non-transactional
-- The index of issue_resolved for a page of GET /api/v2/issues of every project: the
-- lifecycle status, as issueStatusOrderSQL writes its case, model.IssueStatuses in order from 1,
-- over the column unqualified (so a change to the lifecycle needs a new index, as
-- issues_group_status_rank_order does), then the priority, none last, rank, creation time and key.
-- It serves sort=priority group=status.
--
-- issue_key is in the database's collation and rank in byte order, as in
-- issue_resolved_priority_order: 20261210120004 says why, and what the six indexes of the copies
-- share (their expressions, the readiness test of their pages and their concurrent build).
create index concurrently if not exists issue_resolved_status_priority_order
    on issue_resolved ((case status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		end), (coalesce(priority, 4)), rank, created_at, issue_key);
