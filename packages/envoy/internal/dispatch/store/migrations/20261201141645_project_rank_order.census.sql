-- 20261201141645 adds a nullable column with no default. Every existing project takes null,
-- which the new check accepts, so the migration refuses no row.
select 0;
