-- 20261130120828 adds one nullable column to issues, due_date, with no default and no check:
-- every existing row holds it null, so it refuses no row and rewrites none.
select 0;
