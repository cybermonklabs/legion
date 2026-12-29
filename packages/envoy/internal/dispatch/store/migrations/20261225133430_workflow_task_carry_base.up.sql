-- replaces: 20261225133430_workflow_task_carry_base.up.sql sha256:ebd522c5a2e0271294895e6de439d32a086efadb7232bd5c60b01e87bf41ee2f
-- legion-envoy-v58.0.2 has no carried-heads table. The migration that
-- creates it and this key replacement shipped together. Other transactions
-- cannot see the table without a key.
-- squawk-ignore ban-drop-constraint
alter table workflow_task_carried_heads drop constraint workflow_task_carried_heads_pkey;
-- The table is empty when the two shipped migrations first apply.
-- The exclusive lock covers the index build on that empty table.
-- squawk-ignore adding-serial-primary-key-field
alter table workflow_task_carried_heads add primary key
    (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha);
