-- Deletes the history of every task cancellation that a plan write made. Run it only when no process
-- serves a build whose workflowstore.SyncTaskPlan writes workflow_task_cancellations.
drop table workflow_task_cancellations;
