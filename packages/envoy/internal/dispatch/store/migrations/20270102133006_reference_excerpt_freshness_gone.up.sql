-- 20270102133006_reference_excerpt_freshness_gone.up.sql: each passage is read where its link stands.
--
-- No release at or above the rollback floor reads or writes this table. The release before took it out of the key fill,
-- so none ends its row in key_fills.
set local lock_timeout = '500ms';
delete from public.key_fills where table_name = 'reference_excerpt_freshness';
-- legion-envoy-vRELEASE_THREE stopped using reference_excerpt_freshness.
-- squawk-ignore ban-drop-table
drop table public.reference_excerpt_freshness;
drop function public.reference_excerpt_freshness_row_security_stamp();
