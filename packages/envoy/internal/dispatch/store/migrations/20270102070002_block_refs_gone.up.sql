-- 20270102070002_block_refs_gone.up.sql: text_links holds every link.
--
-- No release at or above the rollback floor reads or writes this table.
-- Its foreign keys lie on artifacts and graph_nodes too, so the drop needs those tables free as well.
set local lock_timeout = '500ms';
lock table public.block_refs, public.artifacts, public.graph_nodes in access exclusive mode nowait;
-- legion-envoy-vRELEASE_THREE stopped using block_refs.
-- squawk-ignore ban-drop-table
drop table public.block_refs;
