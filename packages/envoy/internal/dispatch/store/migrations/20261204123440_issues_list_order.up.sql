-- pgmigrate:non-transactional
-- 20261204123440_issues_list_order.up.sql
--
-- The index of every issue in the listing's order, across every project (dispatch://INFRA-7548,
-- Task 10 of its plan). The /api/v2 issue list (GET /api/v2/issues) reads its page's keys in
-- issueListOrder (internal/dispatch/api/issue_queries.go): the lifecycle status as the `case` that
-- issueStatusOrderSQL() writes from model.IssueStatuses, then rank, created_at and key, each
-- ascending with nulls last. With no index in that order a page gathers, sorts and counts every
-- issue its filters keep: at ten times production's issues (163,710), that was 70 to 97% of the
-- plain and column-filter pages' time. Through this index a page reads its keys in order and stops
-- at its limit. 20261204123441_issues_project_list_order holds the same order within one project
-- (GET /api/v2/projects/{key}/issues). INFRA-7641's key statement (dispatch://INFRA-7641) reads
-- the same index.
--
-- The key's first column is the expression written as issueStatusOrderSQL() writes it, so the
-- planner matches it to the listing's `order by`. api's TestTheListOrderIndexesHoldTheListOrder
-- compares the two as PostgreSQL reads them, and fails when they differ: a status added to
-- model.IssueStatuses comes with a migration that builds the index again. The index has no
-- predicate, because the page reads every issue its filters keep.
--
-- Its include columns let a read answer from the index alone, as an index-only scan: the reader's
-- access clause reads project_key, a status filter reads status, INFRA-7641's key statement reads
-- both, and the Board's roots= reads parent_key, so its page reads its matches in order and counts
-- them in one pass with no read of the heap and no sort. The key holds status only inside the
-- expression, from which PostgreSQL cannot read the column back. title and claimed_by stay out:
-- a btree index row holds at most 2,704 bytes, a title may hold 1,000 characters of 4 bytes each,
-- and claimed_by holds the claiming session's origin as its request sent it, so either could make
-- a valid create, rename or claim fail with "index row size exceeds".
--
-- It covers no column the event append writes. The append's update of issues
-- (events.Broker.QueueAppendWithLogins) sets last_seq, last_event_at, last_event_at_seq and
-- updated_at alone, and no index of issues covers any of them, so Postgres can make that update
-- heap-only, which adds no entry to any index of issues. Every column this index covers but
-- created_at is already covered by an earlier index of issues: project_key and rank by
-- issues_project_rank, status by the predicates of issues_open_p0 and issues_done_p0, parent_key
-- by issues_parent_key, key by the primary key. created_at is written by an issue's insert, and no
-- update of an issue changes it. So the index, its include columns among them, loses no heap-only
-- update; an insert, and an update that is not heap-only, writes an entry into it.
--
-- It is built `concurrently`, outside the runner's transaction, because issues is the table every
-- issue write, claim, route and status change writes. A plain build holds SHARE on it for one read
-- of the table, which blocks every one of those writes until it ends. A concurrent build takes
-- SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on, at the cost of two passes over
-- the table and a wait for the transactions already open, each wait bounded at five seconds and
-- tried again as the runner tries every lock wait (pgmigrate.ExecNonTransactional). A failed build
-- leaves an INVALID index of this name on issues, which the planner does not use and the runner
-- drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists issues_list_order on issues (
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
    rank, created_at, key
) include (project_key, status, parent_key);
