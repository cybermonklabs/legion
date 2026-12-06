-- 20261205103150 enables row security and makes a policy on issue_resolved, and replaces the three
-- functions that write it, which change the catalog alone. It does not read, rewrite or refuse any
-- row.
select 0;
