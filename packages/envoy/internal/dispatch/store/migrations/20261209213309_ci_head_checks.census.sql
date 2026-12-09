-- 20261209213309 creates ci_heads, ci_head_checks, ci_head_statuses and ci_parity_mismatches, which
-- hold no row at this schema, and writes no row of any other table: its foreign keys reach only
-- the tables it creates, so nothing is refused or rewritten. It cannot name the tables, which do
-- not exist when the census is taken.
select 0;
