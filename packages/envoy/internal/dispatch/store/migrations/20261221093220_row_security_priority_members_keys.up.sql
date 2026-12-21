-- Validate the keys before the policy uses them.
alter table public.priority_members validate constraint priority_members_issue_project_fkey;
alter table public.priority_members validate constraint priority_members_project_key_present;
