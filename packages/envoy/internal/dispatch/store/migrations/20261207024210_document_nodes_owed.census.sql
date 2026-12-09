-- 20261207024210 creates document_nodes_owed, which is new and holds no row, and adds a function
-- and a trigger on artifacts, which runs only on later deletes and writes at most one queue row
-- each: it reads no row, refuses none and rewrites none. The orphans that stand before it are
-- owed by 20261207024211.
select 0;
