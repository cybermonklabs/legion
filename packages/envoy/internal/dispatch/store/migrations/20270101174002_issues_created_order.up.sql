-- pgmigrate:non-transactional
-- 20270101174002_issues_created_order.up.sql
--
-- The index behind a page of every project's issues in the order in which they were made
-- (GET /api/v2/issues with sort=created): created_at, then key in the C collation. Neither column of a
-- stored issue ever changes, so a reader that follows this order from page to page meets each issue once.
-- A later page starts behind the last issue of the page before it, so with this index it reads the page's
-- own entries, however far down the list it stands. Without it each page sorts every issue.
--
-- It covers no column that the event append writes, so Postgres can still make that update heap-only.
--
-- On a database whose issues are larger than the run builds in place, the run records the build as owed, and
-- the background job of a process whose roles include `worker` builds it once the process serves
-- (store/background-index-builds.md). Until then a page in this order is slow and its answer is the same.
--
-- It is built `concurrently`, outside the runner's transaction, because every issue write writes issues: a
-- concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on.
create index concurrently if not exists issues_created_order
    on issues (created_at, key collate "C");
