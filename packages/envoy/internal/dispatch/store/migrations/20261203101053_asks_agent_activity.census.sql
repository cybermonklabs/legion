-- 20261203101053 adds functions and triggers on asks, which run only on later writes: it refuses
-- and rewrites no existing row. The boot's fill (store.FillAgentProjection) is what counts the
-- asks already stored.
select 0;
