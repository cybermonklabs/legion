-- 20270102070000_cancellation_answers_of_graph_nodes.up.sql — an answer to a cancellation belongs to the plan in graph_nodes.
--
-- workflow_plan_cancellation_answers names its plan by a foreign key to workflow_nodes, which becomes a
-- view, and no key can point to a view. This file makes the key to graph_nodes, which holds each plan
-- since the copy, and the next one drops the old key. Until then both hold. The file asks for the proof
-- of the copy also where no answer is stored yet: an answer to a plan that is not copied would be refused.
--
-- A foreign key holds up the writes of both of its tables, so this file takes both at once and waits
-- for neither: nowait refuses, and the runner tries again.
set local lock_timeout = '500ms';
lock table public.workflow_plan_cancellation_answers, public.graph_nodes in share row exclusive mode nowait;

do $$ begin
  if exists (select from public.workflow_nodes) and not exists (
      select from public.table_copies where copy = 'graph_stores' and proved_at is not null) then
    raise exception 'workflow_nodes holds rows that the graph is not proved to hold'
      using hint = 'First run a release that has 20270101055100_graph_store_copy and not this migration, until its job has stored proved_at in table_copies.';
  end if;
end $$;
-- squawk-ignore constraint-missing-not-valid, adding-foreign-key-constraint
alter table public.workflow_plan_cancellation_answers add constraint workflow_plan_cancellation_answers_graph_plan_fkey
  foreign key (plan_kind, plan_id) references public.graph_nodes (kind, id) on delete cascade;
