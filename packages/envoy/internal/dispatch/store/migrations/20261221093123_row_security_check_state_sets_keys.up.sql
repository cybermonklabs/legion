-- Validate the keys before the policy uses them.
alter table public.check_state_sets validate constraint check_state_sets_issue_project_fkey;
alter table public.check_state_sets validate constraint check_state_sets_project_key_present;
