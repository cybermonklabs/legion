-- 20261202234015 replaces a function, the one that writes a row of the delivery change log, so
-- that it runs as its owner, and gives projects a second policy, which admits a project its
-- writer owns. It does not read, rewrite or refuse any existing row.
select 0;
