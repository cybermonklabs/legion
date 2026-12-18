-- 20261203094525 adds three functions and three statement triggers on events, which run only on
-- later writes: it refuses and rewrites no existing row. The boot fill
-- (store.FillIssueLastEventIDs) covers the events already stored.
select 0;
