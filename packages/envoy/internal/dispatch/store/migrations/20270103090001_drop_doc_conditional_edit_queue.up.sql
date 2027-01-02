-- 20270103090001_drop_doc_conditional_edit_queue.up.sql
--
-- The table points to artifacts, so its drop takes ACCESS EXCLUSIVE on artifacts too, for a catalog-only change. At each
-- try the migration first waits half a second at most for artifacts alone, and then does not wait for the table that goes. So a
-- read or save of a document queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table, and it holds nothing once no server of an older
-- release waits in it.
set local lock_timeout = '500ms';
lock table public.artifacts in access exclusive mode;
lock table public.doc_conditional_edit_queue in access exclusive mode nowait;
-- legion-envoy-v71.1.0 stopped using doc_conditional_edit_queue.
-- squawk-ignore ban-drop-table
drop table public.doc_conditional_edit_queue;
-- squawk-ignore ban-drop-function
drop function public.doc_conditional_edit_queue_row_security_stamp();
