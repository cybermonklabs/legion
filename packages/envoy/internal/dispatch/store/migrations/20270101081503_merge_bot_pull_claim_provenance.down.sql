set local lock_timeout = '3s';

alter table merge_bot_pull_request_claims
    drop column verified_pull_request_id,
    drop column verified_pull_repository_id;
