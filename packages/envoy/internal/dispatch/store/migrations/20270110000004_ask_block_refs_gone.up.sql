-- 20270110000004_ask_block_refs_gone.up.sql: text_links holds every link.
--
-- No release at or above the rollback floor reads or writes this table.
-- Its foreign key lies on asks too, so the drop needs that table free as well.
set local lock_timeout = '500ms';
lock table public.ask_block_refs, public.asks in access exclusive mode nowait;
-- legion-envoy-vRELEASE_THREE stopped using ask_block_refs.
-- squawk-ignore ban-drop-table
drop table public.ask_block_refs;
