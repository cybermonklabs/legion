-- squawk-ignore ban-drop-constraint
alter table workflow_task_carried_heads drop constraint workflow_task_carried_heads_pkey;
-- squawk-ignore adding-serial-primary-key-field
alter table workflow_task_carried_heads add primary key
    (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha);
