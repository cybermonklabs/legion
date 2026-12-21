-- Validate the keys before the policy uses them.
alter table public.issue_components validate constraint issue_components_issue_project_fkey;
alter table public.issue_components validate constraint issue_components_project_key_present;
