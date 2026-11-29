-- 20261117045607 makes block ids unique within an issue: a converted issue's blocks are one
-- document's rows under its tree artifact, and document_blocks' key (artifact_id, block_id) holds
-- each id once there. It creates three tables and a nullable column, writes no row and rewrites
-- none, and replaces artifacts_kind_check with one that admits a fourth kind, `tree`, added not
-- valid. The count is the stored rows the new check would refuse: such a row stays where it is,
-- and every later update of it fails the check. It reads artifacts.kind, which 0001_init creates,
-- so the column is there when a deployment takes this census, before any migration of this
-- release applies. The check being replaced admits three of the four kinds the new one admits, so
-- no stored row is refused, and a non-zero answer would mean a kind reached the column that no
-- release writes. Nothing else of the migration can refuse a stored row: the three tables are new
-- and hold none, and a second row of one block id under one artifact is what document_blocks'
-- primary key has refused since 0121_block_graph, under a tree artifact as under any other.
select count(*)
from artifacts
where kind not in ('doc', 'image', 'file', 'tree');
