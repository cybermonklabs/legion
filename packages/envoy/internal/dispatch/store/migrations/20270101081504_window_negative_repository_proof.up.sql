-- pgmigrate:non-transactional
create index concurrently if not exists pull_request_window_negative_repository_proof
    on public.pull_request_window_facts
    (verified_pull_repository_id, verified_pull_request_id, number,
     verified_repository_head_sha, verified_repository_event_at)
    where verified_cross_repository is true;
