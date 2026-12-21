-- Validate the keys before the policy uses them.
alter table public.issue_role_holders validate constraint issue_role_holders_issue_project_fkey;
alter table public.issue_role_holders validate constraint issue_role_holders_project_key_present;
