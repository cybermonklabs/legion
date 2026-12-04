-- 20261203150231 creates one table, inserts its one cursor row, and creates the function the
-- boot's fill runs: it reads no row of another table, and refuses and rewrites nothing already
-- stored. The fill that the cursor row stands for runs at boot, in committed batches outside
-- every migration transaction (store.FillCommentAnchorArtifacts).
select 0;
