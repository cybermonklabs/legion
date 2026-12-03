-- 20261203101214 creates two tables and an index on the first, functions, and triggers on
-- route_roster, which run only on later writes of its one row: it reads no row and refuses and
-- rewrites nothing already stored. The boot's fill (store.FillAgentProjection) copies the row
-- already stored.
select 0;
