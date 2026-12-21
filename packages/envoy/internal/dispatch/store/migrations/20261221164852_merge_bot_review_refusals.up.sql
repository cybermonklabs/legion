-- Old departures keep NULL. New landing departures record when Dispatch saw them.
-- Review events release a refusal only if they happened at the refused head later.
alter table merge_bot_staging_left add column recorded_at timestamptz;
