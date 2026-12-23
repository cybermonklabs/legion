drop table merge_window_readiness_policy_fences;

alter table merge_window_repositories
    drop column github_readiness_complete_at,
    drop column github_readiness_queue;

alter table pull_request_window_facts
    drop column github_readiness_invalidated_at,
    drop column github_readiness_fence,
    drop column github_readiness;
