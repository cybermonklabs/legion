-- 20261207204505 adds two nullable columns to pull_request_window_facts, mergeable_head and
-- mergeable_base_ref, with no default and no check, and fills them nowhere: every existing row
-- holds null, so it refuses no row and rewrites none.
select 0;
