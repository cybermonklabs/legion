-- 20270101054800_graph_nodes_work_record_triggers.up.sql — the waiting triggers of graph_nodes.
--
-- The same as 20270101054700_graph_tuples_work_record_triggers, for the triggers of workflow_nodes.
-- merge_window_workflow_rows has no condition there, because its function looks at plans and steps
-- alone. Here it has one, so that an edit of any other node does not call the function.
set local lock_timeout = '500ms';

create trigger graph_merge_window_rows after update of attributes on public.graph_nodes
  for each row when (new.kind in ('plan', 'step')) execute function public.graph_merge_window_rows();
create trigger graph_step_node_insert after insert on public.graph_nodes
  for each row when (new.kind = 'step' and new.attributes <> '{}') execute function public.graph_step_node();
create trigger graph_step_node_update after update of kind, id, attributes, made_by on public.graph_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id, old.made_by) is distinct from (new.kind, new.id, new.made_by) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.graph_step_node();
create trigger graph_step_node_delete after delete on public.graph_nodes
  for each row when (old.kind = 'step') execute function public.graph_step_node();
alter table public.graph_nodes enable always trigger graph_step_node_insert,
  enable always trigger graph_step_node_update, enable always trigger graph_step_node_delete;
