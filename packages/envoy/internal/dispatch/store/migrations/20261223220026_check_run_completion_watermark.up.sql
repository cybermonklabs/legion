-- The last completion possibly sent for this run, including when GitHub's answer was lost.
-- Existing rows learn their completion time from GitHub before their next conclusion update.
alter table check_run_verdicts add column completed_at timestamptz;
