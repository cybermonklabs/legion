-- 20261130222910 adds one nullable column to pull_request_window_facts, closed_head, with no
-- default and no check, and fills it nowhere: every existing row holds null, so it refuses no row
-- and rewrites none.
select 0;
