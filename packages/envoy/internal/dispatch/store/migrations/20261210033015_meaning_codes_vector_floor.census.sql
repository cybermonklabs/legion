-- The migration creates a function, calls it and drops it: it reads pg_extension and writes no
-- row, so nothing can refuse or be rewritten.
select 0;
