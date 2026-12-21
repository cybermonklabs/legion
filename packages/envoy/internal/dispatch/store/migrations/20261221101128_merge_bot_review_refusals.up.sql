-- Old departures keep NULL. New landing departures record when Dispatch saw them.
-- Review events release a refusal only if they happened at the refused head later.
alter table merge_bot_staging_left add column recorded_at timestamptz;

create index merge_bot_staging_left_post_rule on merge_bot_staging_left (repo, number, head)
    where reason in ('group_check_failed', 'refused');
