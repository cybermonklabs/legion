-- pgmigrate:non-transactional
-- The index for a page of GET /api/v2/issues grouped by status, newest first (group=status
-- sort=-created): the lifecycle status, then creation time and key, both newest first, the key in
-- byte order, the order issueListOrdering.sql writes for it
-- (internal/dispatch/api/issue_queries.go). The page reads it into its limit rather than sorting
-- every issue the filters match, where the request names no project (groupedIssueListsV2).
--
-- Its first column is the lifecycle's case over status exactly as issueStatusOrderSQL writes it,
-- model.IssueStatuses in order from 1, with the column unqualified: the planner reads an index in
-- an order only where the index's expression is the order's own. So a change to the lifecycle
-- needs a new index of the new expression, and until one exists the page sorts and
-- TestIssueListV2WalksAnIndexForGroupedOrders fails. created_at and key are in the order's own
-- collations and directions, key collate "C" as in issues_created_order.
--
-- Every insert into issues adds an entry to it, and so does every update Postgres does not write
-- as heap-only: an update of any indexed column, a status or board move among them. It reads
-- status, created_at and key, each of which another index of issues reads already (status in the
-- predicates of issues_open_p0, issues_done_p0 and issues_in_flight, which keep a status move off
-- the heap-only path before this index), so it takes no update off the heap-only path: the event
-- append's update of issues, which changes last_seq, last_event_at, last_event_at_seq and
-- updated_at, changes none of them and stays heap-only.
--
-- It is built concurrently because every issue write updates issues: a plain build holds SHARE
-- while it scans the table and blocks ordinary writes. A concurrent build takes SHARE UPDATE
-- EXCLUSIVE, which no ordinary read or write waits on. A failed build leaves an INVALID index of
-- this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again on its next
-- attempt or boot. No constraint depends on this index.
create index concurrently if not exists issues_group_status_created_order
    on issues ((case status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		end), created_at desc, key collate "C" desc);
