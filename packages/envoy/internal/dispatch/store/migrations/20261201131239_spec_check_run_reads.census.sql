-- 20261201131239 creates spec_check_run_reads, which holds no row at this schema, and writes no
-- row of any other table: nothing is refused or rewritten. It cannot name the table, which does
-- not exist when the census is taken.
select 0;
