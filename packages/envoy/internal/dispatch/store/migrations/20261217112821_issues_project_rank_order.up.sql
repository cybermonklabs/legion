-- pgmigrate:non-transactional
-- 20261217112821_issues_project_rank_order.up.sql
--
-- The index behind a page of one project's issues in the one board order: an equality on
-- project_key, then rank, created_at and key, the key term in the C collation as in
-- issues_rank_order (20261217112820). issues_project_rank (project_key, rank) alone leaves the ties
-- of rank unordered, so such a page sorted every row of its rank prefix; with this index it reads
-- the page's entries in order. issues_project_rank stays for the readers that use it.
--
-- Built `concurrently` for the reason 20261217112820 gives.
create index concurrently if not exists issues_project_rank_order
    on issues (project_key, rank, created_at, key collate "C");
