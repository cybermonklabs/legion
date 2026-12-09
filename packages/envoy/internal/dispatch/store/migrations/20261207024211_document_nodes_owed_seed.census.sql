-- 20261207024211 writes only document_nodes_owed, which 20261207024210 of the same release creates
-- and which holds no row at deploy; it refuses and rewrites no existing row. The rows it inserts
-- are orphans owed the sweep, not a rewrite, and a non-zero count would refuse every deploy over a
-- store that holds one.
select 0;
