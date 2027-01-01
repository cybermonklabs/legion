set local lock_timeout = '3s';

alter table pull_request_heads
    drop column verified_repository_pull_request_id,
    drop column verified_repository_pull_repository_id,
    drop column task_repository_refresh_after,
    drop column task_base_route_read_at,
    drop column task_base_route_event_at,
    drop column task_base_refresh_after;
