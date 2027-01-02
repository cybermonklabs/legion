-- 20270102060003_verification_owe_workflow_nodes.up.sql
--
-- A step, plan, attestation, pull request attestation or attestation run node marks the issue it
-- names (attributes->>'issue') owed to the verification writer. An attestation run node is the one
-- a run's correction writes alone (workflowstore.PutAttestation).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_nodes alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys (project_key, the target and copied parties) changes no decision and marks nothing.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_nodes_insert after insert on workflow_nodes
  for each row when (new.kind in ('step', 'plan', 'attestation', 'pull_request_attestation', 'attestation_run'))
  execute function verification_owe_on_workflow_nodes();
create trigger verification_owe_workflow_nodes_update after update on workflow_nodes
  for each row when ((old.kind in ('step', 'plan', 'attestation', 'pull_request_attestation', 'attestation_run')
    or new.kind in ('step', 'plan', 'attestation', 'pull_request_attestation', 'attestation_run'))
    and (old.kind, old.id, old.supertag, old.visibility, old.state, old.attributes, old.made_at, old.made_by, old.source_event, old.plan_cancellation_answers)
    is distinct from (new.kind, new.id, new.supertag, new.visibility, new.state, new.attributes, new.made_at, new.made_by, new.source_event, new.plan_cancellation_answers))
  execute function verification_owe_on_workflow_nodes();
create trigger verification_owe_workflow_nodes_delete after delete on workflow_nodes
  for each row when (old.kind in ('step', 'plan', 'attestation', 'pull_request_attestation', 'attestation_run'))
  execute function verification_owe_on_workflow_nodes();
