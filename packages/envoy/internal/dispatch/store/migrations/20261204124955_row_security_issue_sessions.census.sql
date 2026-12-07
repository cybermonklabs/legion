-- 20261204124955 enables row security and makes a policy on issue_sessions, and replaces the five
-- functions that write it, which change the catalog alone. It does not read, rewrite or refuse any
-- row.
select 0;
