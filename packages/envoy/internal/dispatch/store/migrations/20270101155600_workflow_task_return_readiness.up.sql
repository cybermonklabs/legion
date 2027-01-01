alter table workflow_task_take_requests
    add column return_readiness_revision bigint,
    add constraint workflow_task_take_requests_return_readiness_check check (
        return_readiness_revision is null or
        (return_readiness_revision > 0 and return_digest is not null and attempt is not null)
    ) not valid;
