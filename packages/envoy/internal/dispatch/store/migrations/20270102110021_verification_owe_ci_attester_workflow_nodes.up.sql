-- 20270102110021_verification_owe_ci_attester_workflow_nodes.up.sql
--
-- A step or plan node marks each issue whose check holds a CI result that the node's issue recorded
-- owed to the verification writer: whether the result counts reads that issue's steps and plan. The
-- triggers of 20270102060003 mark the node's own issue.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_nodes alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_nodes_ci_attester_insert after insert on workflow_nodes
  for each row when (new.kind in ('step', 'plan'))
  execute function verification_owe_on_ci_attester_nodes();
create trigger verification_owe_workflow_nodes_ci_attester_update after update on workflow_nodes
  for each row when ((old.kind in ('step', 'plan') or new.kind in ('step', 'plan'))
    and (old.kind, old.id, old.state, old.attributes, old.made_at) is distinct from (new.kind, new.id, new.state, new.attributes, new.made_at))
  execute function verification_owe_on_ci_attester_nodes();
create trigger verification_owe_workflow_nodes_ci_attester_delete after delete on workflow_nodes
  for each row when (old.kind in ('step', 'plan'))
  execute function verification_owe_on_ci_attester_nodes();
