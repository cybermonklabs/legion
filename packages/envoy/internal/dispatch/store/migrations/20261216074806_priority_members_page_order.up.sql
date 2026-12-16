-- pgmigrate:non-transactional
-- 20261216074806_priority_members_page_order.up.sql
--
-- `priority_members_page_order` on `priority_members (priority_id, <status order>, rank,
-- created_at, issue_key) include (closed_at, status, project_key, own, inherited, inherited_via)`:
-- the key of priority_members_order (20261206095645), with every column a page of one priority's
-- issues tests carried in each entry.
--
-- Why the columns. A caller who does not see every project reads the priority's members it reaches
-- through issues it sees (api/issue_queries.go, priorityMemberSeen): a test of the row's
-- `project_key`, `own`, `inherited` and `inherited_via` (20261216054449). priority_members_order
-- carries none of them, so a page held to such a caller read the table's row of each entry it
-- passed; Postgres could not tell how many entries the test keeps, and it priced that read of a
-- priority's 7,530 members (cmd/dispatch-seed at --scale 1, with a statement of the priority on
-- each issue of one project that has a parent or a child) above a scan of the whole table and a
-- sort, and read the page at offset 100 in 12.3 ms against 4.0 ms for a caller who sees every row.
-- With every column in the entry, the page reads the index alone, in its order, and stops one
-- entry past the page.
--
-- Why priority_members_order stays. Its entries are narrow, so the count of a page for a caller
-- who sees every row, which tests `closed_at` alone, reads it alone for fewer pages than this
-- index. With priority_members_order dropped, the plan made for that count's arguments scanned
-- the whole table instead (TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex, run
-- measure-e2cprio-2).
--
-- Why `status` beside the expression of it. Postgres reads an index alone for a query only where
-- the index carries every column the query names, and it does not count an expression over
-- `status` as carrying `status`; each page orders by that expression (api/priority_page.go,
-- priorityPageOrder), so without the column it read the table's row of each entry even for a
-- caller who sees every row. `closed_at` serves a page of open issues alone, as it did. The same
-- index serves the held `advances` filter of the listing (issueAdvancesFilterTermsStoredSeen), which
-- reads a priority's members by `priority_id` and tests the same columns.
--
-- `<status order>` is priority_members_order's expression, word for word, and `rank` sorts in its
-- column's collation, `"C"`, so a change to `model.IssueStatuses` needs a new index here too
-- (TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex fails naming the sort a plan then makes).
-- The triggers that keep priority_members (20261206010101, 20261206095643) and its one writer of
-- rows (priority_members_recompute) write every column this index holds.
--
-- It is built `concurrently`, outside the runner's transaction, for the reason 20261206095645
-- gives: priority_members is the table every member issue's write writes at its commit, and a
-- plain build holds SHARE on it for one read of the table, which blocks each such commit until it
-- ends. A failed build leaves an INVALID index of this name on priority_members, which the runner
-- drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists priority_members_page_order on priority_members (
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
) include (closed_at, status, project_key, own, inherited, inherited_via);
