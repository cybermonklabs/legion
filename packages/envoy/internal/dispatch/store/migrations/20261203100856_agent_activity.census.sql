-- 20261203100856 creates two tables, inserts the one cursor row of the second, and creates
-- functions that later triggers and the boot's fill run: it reads no row of another table, and
-- refuses and rewrites nothing already stored. The fill that the cursor row stands for runs at
-- boot, in committed batches outside every migration transaction (store.FillAgentProjection).
select 0;
