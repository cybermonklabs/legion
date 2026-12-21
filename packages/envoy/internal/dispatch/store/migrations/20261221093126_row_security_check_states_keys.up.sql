-- Validate the keys before the policy uses them.
alter table public.check_states validate constraint check_states_issue_project_fkey;
alter table public.check_states validate constraint check_states_project_key_present;
