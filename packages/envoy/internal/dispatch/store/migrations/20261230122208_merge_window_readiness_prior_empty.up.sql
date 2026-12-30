-- Keep the preceding empty readiness census so a gap needs two empty answers.

alter table merge_window_repositories add column github_readiness_prior_empty_at timestamptz;

alter table workflow_task_readiness_base_tips add column pushed_at timestamptz;
