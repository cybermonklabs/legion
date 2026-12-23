alter table pull_request_window_facts
    add column github_readiness jsonb,
    add column github_readiness_fence jsonb,
    add column github_readiness_invalidated_at timestamptz;

alter table merge_window_repositories
    add column github_readiness_complete_at timestamptz,
    add column github_readiness_queue jsonb;

create table merge_window_readiness_policy_fences (
    repo text not null,
    ruleset_id bigint not null,
    recorded_at timestamptz not null,
    witness jsonb not null,
    primary key (repo, ruleset_id)
);
