-- Run by hand, outside a transaction. An image rollback can leave this index in place: the release before reads
-- through it. Before it is dropped, build the index that it replaced, or each read of a commit's check runs scans
-- the table: create index concurrently if not exists ci_check_runs_head on ci_check_runs (lower(repo), head_sha)
drop index concurrently if exists ci_check_runs_head_suite_created;
