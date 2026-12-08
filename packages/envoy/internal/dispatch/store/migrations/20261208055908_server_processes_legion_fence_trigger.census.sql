-- 20261208055908 creates, or replaces with the same definition, the Legion fence's trigger on
-- server_processes: it reads no stored row, refuses none and rewrites none, and the trigger runs
-- only on later inserts, so the census counts nothing.
select 0;
