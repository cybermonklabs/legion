-- 20261128230939 creates three tables, which hold no row at this schema, replaces the counting
-- functions, which run only on later writes, and adds search_coverage_issues.project_key and writes
-- it on the state rows stored before it, from their issues: it refuses no row and changes no value
-- any reader had before it, so there is nothing to inspect before the deploy, as 0133 says of its
-- own fill. It cannot name the new tables or the new column, which do not exist yet when the census
-- is taken.
select 0;
