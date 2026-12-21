-- Validate the keys before the policy uses them.
alter table public.user_issue_state validate constraint user_issue_state_issue_project_fkey;
alter table public.user_issue_state validate constraint user_issue_state_project_key_present;
