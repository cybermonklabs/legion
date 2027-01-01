-- 20270101051002_drop_doc_conditional_edit_queue.up.sql
--
-- The table points to artifacts, so its drop takes ACCESS EXCLUSIVE on artifacts too, for a catalog-only change. nowait
-- asks for both at once: no read or save of a document queues behind this migration, and the runner tries again where
-- another transaction holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table, and it holds nothing once no server of such a
-- release waits in it.
lock table public.artifacts, public.doc_conditional_edit_queue in access exclusive mode nowait;
-- legion-envoy-v71.1.0 stopped using doc_conditional_edit_queue.
-- squawk-ignore ban-drop-table
drop table public.doc_conditional_edit_queue;
-- squawk-ignore ban-drop-function
drop function public.doc_conditional_edit_queue_row_security_stamp();
