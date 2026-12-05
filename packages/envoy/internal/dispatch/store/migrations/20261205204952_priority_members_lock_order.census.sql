-- 20261205204952 replaces the function of the trigger that keeps session_titles and creates an
-- immediate trigger on priority_tuples that sets a transaction-local setting: it reads no existing
-- row, refuses none and rewrites none.
select 0;
