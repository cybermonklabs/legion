set local lock_timeout = '3s';

alter table pull_request_window_facts
    drop column verified_repository_received_at,
    drop column verified_repository_event_at,
    drop column verified_repository_head_sha,
    drop column verified_pull_request_id,
    drop column verified_pull_repository_id,
    drop column verified_cross_repository;
