-- 20261202084234 creates check_results_retention and check_results_retention_held, which hold
-- no row other than the cursor's at this schema: nothing is refused or rewritten. It cannot name
-- the tables, which do not exist when the census is taken.
select 0;
