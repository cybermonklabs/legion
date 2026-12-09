-- 20261209140658 adds one column to pull_request_heads with a constant default, so every stored
-- row takes that default without being rewritten and none is refused. It cannot name the column,
-- which does not exist when the census is taken.
select 0;
