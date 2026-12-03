-- 20261117045607 makes block ids unique within an issue: a converted issue's blocks are one
-- document's rows under its tree artifact, and document_blocks' key (artifact_id, block_id) holds
-- each id once there. It creates three tables and a nullable column, and writes no row and
-- rewrites none: the three tables are new and hold none, and a second row of one block id under
-- one artifact is what document_blocks' primary key has refused since 0121_block_graph, under a
-- tree artifact as under any other. It adds no constraint to a table that holds rows, and the
-- census names no table only a pending migration creates, so it counts nothing. The number of
-- existing rows this migration would refuse or rewrite is therefore 0.
select 0
