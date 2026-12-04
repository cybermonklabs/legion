-- 20261203101021 adds functions and triggers on events, which run only on later writes: it
-- refuses and rewrites no existing row. The boot's fill, whose cursor row 20261203100856 creates
-- (store.FillAgentProjection), is what counts the events already stored.
select 0;
