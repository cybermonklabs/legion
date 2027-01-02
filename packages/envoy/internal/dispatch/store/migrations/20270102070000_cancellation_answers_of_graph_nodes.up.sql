-- 20270102070000_cancellation_answers_of_graph_nodes.up.sql — an answer to a cancellation belongs to the plan in graph_nodes.
--
-- workflow_plan_cancellation_answers names its plan by a foreign key to workflow_nodes, which becomes a
-- view, and no key can point to a view. This file makes the key to graph_nodes, which holds each plan
-- since the copy, and the next one drops the old key. Until then both hold. An answer to a plan that is
-- not copied would be refused.
--
-- So the file asks for the proof of the copy, and for that of all four old tables: the copy job of an
-- older server ends at the first of them that is a view, so a later file could not wait for it any more.
-- Where all four are empty, the file records the proof itself. The triggers of
-- 20270101055100_graph_store_copy have copied each row that an open transaction holds, and copy each later one.
--
-- A foreign key holds up the writes of both of its tables, so this file takes both at once and waits
-- for neither: nowait refuses, and the runner tries again.
set local lock_timeout = '500ms';
lock table public.workflow_plan_cancellation_answers, public.graph_nodes in share row exclusive mode nowait;

do $$ declare held text; begin
  if exists (select from public.table_copies where copy = 'graph_stores' and proved_at is not null) then
    return;
  end if;
  held := case when exists (select from public.workflow_nodes) then 'workflow_nodes'
    when exists (select from public.workflow_tuples) then 'workflow_tuples'
    when exists (select from public.priority_nodes) then 'priority_nodes'
    when exists (select from public.priority_tuples) then 'priority_tuples' end;
  if held is not null then
    raise exception '% holds rows that the graph is not proved to hold', held
      using hint = 'First run a release that has 20270101055100_graph_store_copy and not this migration, until its job has stored proved_at in table_copies.';
  end if;
  update public.table_copies set proved_at = now() where copy = 'graph_stores';
end $$;
-- squawk-ignore constraint-missing-not-valid, adding-foreign-key-constraint
alter table public.workflow_plan_cancellation_answers add constraint workflow_plan_cancellation_answers_graph_plan_fkey
  foreign key (plan_kind, plan_id) references public.graph_nodes (kind, id) on delete cascade;
