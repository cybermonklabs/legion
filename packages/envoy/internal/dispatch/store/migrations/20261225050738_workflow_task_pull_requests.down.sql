alter table pull_request_heads
    drop column pull_request_author,
    drop column verified_repository_event_at,
    drop column verified_repository_head_sha,
    drop column verified_head_repository;

drop table workflow_task_pull_requests;
