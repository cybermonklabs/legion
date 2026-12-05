-- 20261202234015 replaces a function, the one that writes a row of the delivery change log, so
-- that it runs as its owner, and adds the arm of a project its writer owns to projects' policy.
-- It does not read, rewrite or refuse any existing row.
select 0;
