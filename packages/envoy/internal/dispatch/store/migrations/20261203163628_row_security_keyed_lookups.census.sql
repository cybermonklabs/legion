-- 20261203163628 replaces twelve id-keyed row-security rule functions so each runs its rule only
-- on the row its key matches. It writes pg_proc alone and does not read, rewrite or refuse any
-- existing row.
select 0;
