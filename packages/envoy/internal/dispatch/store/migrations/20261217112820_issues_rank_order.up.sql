-- pgmigrate:non-transactional
-- 20261217112820_issues_rank_order.up.sql
--
-- The index behind a page of the one board order across every project (GET /api/v1/issues with
-- order=rank, GET /api/v2/issues with sort=rank): rank, then created_at, then key. The rank column
-- already compares as bytes (0049_issue_rank_c_collation); the key term takes the C collation too,
-- so two issues tied on rank and creation time keep one order in the index, in the page's order by
-- and in a reader that compares keys as bytes. Without it, the database's collation would weigh
-- punctuation last and put AB1-1 before AB-2. With this index a page of 250 reads 250 index
-- entries in order and sorts none.
--
-- It is built `concurrently`, outside the runner's transaction, because issues is the table every
-- issue write writes: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or
-- write waits on. A failed build leaves an INVALID index of this name, which the runner drops with
-- DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists issues_rank_order
    on issues (rank, created_at, key collate "C");
