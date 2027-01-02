-- 20270110000001_refs_gone.up.sql: text_links holds every link.
--
-- No release at or above the rollback floor reads or writes this table.
set local lock_timeout = '500ms';
-- legion-envoy-vRELEASE_THREE stopped using refs.
-- squawk-ignore ban-drop-table
drop table public.refs;
