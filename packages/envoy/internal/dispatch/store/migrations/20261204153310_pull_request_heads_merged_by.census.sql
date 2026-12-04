-- 20261204153310 adds three nullable columns with no default to pull_request_heads, which writes
-- the catalog alone, and creates github_request_allowances: it reads no existing row, refuses
-- none and rewrites none. The new table does not exist when the census runs.
select 0;
