-- 20270102070007_reference_excerpt_backoff_gone.up.sql: each passage is read where its link stands.
--
-- No release at or above the rollback floor reads or writes this table.
set local lock_timeout = '500ms';
-- legion-envoy-vRELEASE_THREE stopped using reference_excerpt_backoff.
-- squawk-ignore ban-drop-table
drop table public.reference_excerpt_backoff;
