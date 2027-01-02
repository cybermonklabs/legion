-- 20270102133005_ask_block_refs_gone.up.sql: text_links holds every link.
--
-- No release at or above the rollback floor reads or writes this table. Its foreign key names asks, so the drop locks
-- that table too: it waits for asks alone, and then takes this table at once or not at all.
set local lock_timeout = '500ms';
lock table public.asks in access exclusive mode;
lock table public.ask_block_refs in access exclusive mode nowait;
-- legion-envoy-vRELEASE_THREE stopped using ask_block_refs.
-- squawk-ignore ban-drop-table
drop table public.ask_block_refs;
