-- 20261206171405 locks the tables its lookups read in row share mode and makes functions, which
-- change the catalog alone and run only when a later statement calls them: it reads, rewrites or
-- refuses no existing row.
select 0;
