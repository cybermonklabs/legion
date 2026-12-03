-- 20261117002045 creates artifact_retirements, a new table that holds no row at this schema: it
-- refuses no row and rewrites no value any reader had before it. It cannot name the table, which
-- does not exist when the census is taken. The number of existing rows this migration would refuse
-- or rewrite is therefore 0.
select 0
