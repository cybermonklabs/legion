-- 20270102133003_block_refs_gone.up.sql: text_links holds every link.
--
-- No release at or above the rollback floor reads or writes this table. Its foreign key names artifacts, so the drop locks
-- that table too: it waits for artifacts alone, and then takes this table at once or not at all.
set local lock_timeout = '500ms';
lock table public.artifacts in access exclusive mode;
lock table public.block_refs in access exclusive mode nowait;
-- legion-envoy-vRELEASE_THREE stopped using block_refs.
-- squawk-ignore ban-drop-table
drop table public.block_refs;
