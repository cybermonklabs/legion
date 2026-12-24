-- pgmigrate:non-transactional
-- replaces: 20261206095645_priority_members_order_index.up.sql sha256:785d3aec9ec3ba844fb68e27329900a9a21853c0b3f22eadc1fdfbf5b59e061b
-- 20261206095645_priority_members_order_index.up.sql
--
-- The index a page of one priority's issue list reads: `priority_members_order` on
-- `priority_members (priority_id, <status order>, rank, created_at, issue_key) include (closed_at)`.
-- GET /api/v1/issues orders its rows by the lifecycle status, the rank, the creation time and the
-- key (api/issue_queries.go, issueListOrder), and a request for a page of one priority's issues and
-- nothing else (api/priority_page.go, priorityPageQuery) reads that priority's entries of this
-- index in that order and stops one entry past the page's end, so it sorts nothing, where the
-- listing's text reads every member issue and sorts them. At an offset it still reads the entries
-- before the page, and a page of open issues alone reads the closed entries it skips. The page's
-- `total` is a count of the same priority's entries, with `closed_at is null` where the request
-- asks for open issues alone, which the index answers alone since it carries `closed_at`: an
-- index-only scan reads no row of the table once the table is vacuumed.
--
-- `<status order>` is the listing's own expression over the status, the CASE that
-- issueStatusOrderSQL writes from model.IssueStatuses, in its order, with the place 10 for a status
-- outside it (issueStatusOutsidePlace): the listing's own CASE leaves such a status null, which
-- sorts after 1 to 9 as 10 does, so the index's order is still the listing's, and a cursor's row
-- comparison (api/priority_page.go, priorityPageQuery) orders such a row where a null place would
-- compare as unknown and drop it. Postgres reads an expression index only for a query that writes
-- the same expression, so a change to that list needs a new index whose expression holds the new
-- list, and TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex fails naming the sort a plan
-- then makes. `rank` is `collate "C"` (20261206095642), the byte order `issues.rank` compares in,
-- and `issue_key` the database's collation, as `issues.key`, so the index's order is the listing's.
--
-- 20261206095642 stores `rank` and `created_at` and 20261206010100 the status and the close of
-- each member issue, which the triggers of 20261206010101 and 20261206095643 keep, so every write
-- of a member's status, rank or close writes this index too. An event append's update of issues
-- writes none of them.
--
-- It is built `concurrently`, outside the runner's transaction, because priority_members is the
-- table every member issue's write writes at its commit: a plain build holds SHARE on it for one
-- read of the table, which blocks each such commit until it ends, where a concurrent build takes
-- SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on (20261206010103 gives the same
-- reason for issues). A failed build leaves an INVALID index of this name on priority_members,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
--
-- The cutover requires all three fills done: membership, fields and order. Its statement
-- (api/priority_page.go, priorityPageQuery) serves GET /api/v1/issues?advances=<id> with no other
-- keys but open, limit, offset and after, paged or complete, and GET /api/v2/issues' offset pages
-- of the same request (priorityPageRequest).
-- A page joins issues for its keys alone after reading limit plus one entries, and counts
-- total from the same priority's index entries. On the corpus of production's counts the first
-- and next pages of 200 of the largest priority's open issues each read 201 entries without a
-- sort, under custom and generic plans, and total fetched no heap row
-- (TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex).
-- Other request shapes, and these listings until the fills are done, use the general listing
-- (TestAPriorityPageAnswersAsTheGeneralListing). That fallback answers no next_after even when
-- more rows follow; callers page by total, limit and offset. A cursor page answers offset 0,
-- because its issues follow the cursor's row rather than an offset.
-- graphcensus.CensusPriorityMembers compares rank and created_at beside the seven stored fields.
-- A rollback leaves the columns, functions, trigger and index, kept right by either build's writes.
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
