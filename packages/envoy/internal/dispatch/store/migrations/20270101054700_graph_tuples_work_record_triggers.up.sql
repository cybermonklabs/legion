-- 20270101054700_graph_tuples_work_record_triggers.up.sql — the waiting triggers of graph_tuples.
--
-- Each has the condition of the trigger that it will replace on priority_tuples or workflow_tuples.
-- No other row of this table meets one of them: no other node has the kind `step`, and only an issue
-- that advances a priority has a link `advances`. The functions do nothing yet
-- (20270101054600_graph_work_record_trigger_functions).
--
-- Making a trigger holds up the writes of this table, and no read. The lock is taken once, and the
-- statements after it read and rewrite no row.
set local lock_timeout = '500ms';

create constraint trigger graph_priority_members after insert on public.graph_tuples deferrable initially deferred
  for each row when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function public.graph_priority_members_recompute();
create trigger graph_priority_members_exclusive after insert on public.graph_tuples
  for each row when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function public.graph_priority_members_exclusive();
create trigger graph_step_link_insert after insert on public.graph_tuples
  for each row when (new.from_kind = 'step' and new.kind = 'part_of' and new.to_kind = 'issue' and new.asserted)
  execute function public.graph_step_link();
create trigger graph_step_link_update after update of seq, from_kind, from_id, kind, to_kind, to_id, asserted on public.graph_tuples
  for each row when ((old.from_kind = 'step' and old.kind = 'part_of' and old.to_kind = 'issue' and old.asserted) or
    (new.from_kind = 'step' and new.kind = 'part_of' and new.to_kind = 'issue' and new.asserted))
  execute function public.graph_step_link();
create trigger graph_step_link_delete after delete on public.graph_tuples
  for each row when (old.from_kind = 'step' and old.kind = 'part_of' and old.to_kind = 'issue' and old.asserted)
  execute function public.graph_step_link();
alter table public.graph_tuples enable always trigger graph_step_link_insert,
  enable always trigger graph_step_link_update, enable always trigger graph_step_link_delete;
