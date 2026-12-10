-- pgmigrate:non-transactional
-- The index of issue_resolved for a page of GET /api/v2/issues of every project (INFRA-8202): the
-- lifecycle status (as issue_resolved_status_priority_order), then the copy of the issue's newest
-- event id newest first, 0 for an issue with no event (coalesce(last_event_id, 0), as
-- issueLastEventOrder sorts it), then the key in byte order newest first. It serves sort=-updated
-- group=status.
--
-- Each expression is the one the page's walk sorts by over the copies 20261210120000 adds
-- (api's resolvedWalkFields), with the column unqualified: the planner reads an index in an order
-- only where the index's expression is the order's own. Every expression is never null, so a page
-- after a position seeks it by one row comparison (positionSeeks).
--
-- The page walks it in the statement that tests issue_resolved_values_fill (20261210120003) done,
-- and sorts the filtered rows until then (api's resolvedPageRows), so it is read only once every
-- row holds its copies. issue_resolved is one row per issue; each write of the copies or of a
-- column this index reads (writers 1 and 5 of 20261210120000, issue_resolved_recompute's priority)
-- adds an entry to it, and the pull request gives the write cost of these indexes at 221,230
-- issues.
--
-- It is built concurrently, in a migration of its own, as the store README asks of every index on
-- a table every issue write reaches: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot. No
-- constraint depends on it.
create index concurrently if not exists issue_resolved_status_last_event_order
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
		end), (coalesce(last_event_id, 0)) desc, issue_key collate "C" desc);
