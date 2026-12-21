-- Validate the keys before the policy uses them.
alter table public.issue_component_members validate constraint issue_component_members_issue_project_fkey;
