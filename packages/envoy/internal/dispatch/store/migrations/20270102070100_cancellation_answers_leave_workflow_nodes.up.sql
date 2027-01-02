-- 20270102070100_cancellation_answers_leave_workflow_nodes.up.sql — the second half of 20270102070000_cancellation_answers_of_graph_nodes.
--
-- The drop of a foreign key stops the reads of both of its tables. workflow_nodes is busy, so the file
-- waits for it alone, and holds nothing while it waits. Then it takes the other table or refuses.
set local lock_timeout = '500ms';
lock table public.workflow_nodes in access exclusive mode;
lock table public.workflow_plan_cancellation_answers in access exclusive mode nowait;
-- legion-envoy-v106.0.0 names this key nowhere, and the key to graph_nodes holds the same.
-- squawk-ignore ban-drop-constraint
alter table public.workflow_plan_cancellation_answers drop constraint workflow_plan_cancellation_answers_plan_kind_plan_id_fkey;
