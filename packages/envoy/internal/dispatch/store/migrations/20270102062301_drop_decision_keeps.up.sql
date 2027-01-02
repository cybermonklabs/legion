-- 20270102062301_drop_decision_keeps.up.sql: the table decision_keeps goes.
--
-- 20270102062300_agreements_old_places_cut found in agreements all that it held, and took away the triggers that wrote it.
--
-- The foreign key of the table points to artifacts, so its drop takes ACCESS EXCLUSIVE on artifacts too. That lock waits
-- 500 ms at most, and the table's own waits for nobody, because no server reads or writes it.
set local lock_timeout = '500ms';
lock table public.artifacts in access exclusive mode;
lock table public.decision_keeps in access exclusive mode nowait;
-- legion-envoy-v107.3.0 stopped using decision_keeps: its key fill leaves the table alone. No server since legion-envoy-v102.7.0
-- reads or writes it otherwise.
-- squawk-ignore ban-drop-table
drop table public.decision_keeps;
