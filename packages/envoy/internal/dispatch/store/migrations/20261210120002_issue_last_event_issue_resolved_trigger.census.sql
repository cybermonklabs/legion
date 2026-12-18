-- 20261210120002 creates three deferred constraint triggers on issue_last_event, which run only on
-- later writes: it reads no existing row, refuses none and rewrites none.
select 0;
