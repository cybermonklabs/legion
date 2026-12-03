-- 20261203001010 creates refs_one_source_seed, a new table, and inserts its one row. It reads at
-- most one row of each source table, through `exists`, to decide whether that row says done, and
-- it refuses and rewrites no existing row. The sources that row records the walk's progress over
-- are owed later, by the walk the reference drains' loop runs in committed batches outside every
-- migration transaction (store.WalkRefsOneSourceSeed).
select 0;
