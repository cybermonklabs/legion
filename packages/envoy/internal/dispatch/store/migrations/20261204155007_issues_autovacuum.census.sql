-- 20261204155007 sets two autovacuum storage parameters on issues and does nothing else: it writes
-- the table's pg_class row under SHARE UPDATE EXCLUSIVE, which no read or write of an issue waits
-- on, and it reads, refuses and rewrites no row of issues. Every row stays as it is, so this census
-- counts nothing.
select 0;
