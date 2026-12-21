-- Validate the keys before the policy uses them.
alter table public.issue_sessions validate constraint issue_sessions_project_key_present;
