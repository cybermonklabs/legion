-- 20261210120001 creates two deferred constraint triggers on issues, which run only on later
-- writes: it reads no existing row, refuses none and rewrites none.
select 0;
