-- Validate the keys before the policy uses them.
alter table public.check_state_serials validate constraint check_state_serials_issue_project_fkey;
alter table public.check_state_serials validate constraint check_state_serials_project_key_present;
