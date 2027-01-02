-- Drops the copy of the keys of workflow_task_attempts, its fill mark and the triggers that wrote it.
-- 20270102030400_stop_workflow_task_attempt_keys compared the copy and ended its writes.
--
-- No .down.sql: no release at or above the rollback floor reads the copy.
set local lock_timeout = '3s';
lock table public.workflow_task_attempts, public.workflow_task_attempt_keys, public.workflow_task_attempt_keys_fill
    in access exclusive mode nowait;

drop trigger workflow_task_attempt_keys_insert on public.workflow_task_attempts;
drop trigger workflow_task_attempt_keys_update on public.workflow_task_attempts;
drop trigger workflow_task_attempt_keys_delete on public.workflow_task_attempts;

-- The three dropped triggers were its only callers.
-- squawk-ignore ban-drop-function
drop function public.workflow_task_attempt_keys_write();

-- legion-envoy-vX.Y.Z stopped using workflow_task_attempt_keys.
-- squawk-ignore ban-drop-table
drop table public.workflow_task_attempt_keys;

-- legion-envoy-vX.Y.Z stopped using workflow_task_attempt_keys_fill.
-- squawk-ignore ban-drop-table
drop table public.workflow_task_attempt_keys_fill;
