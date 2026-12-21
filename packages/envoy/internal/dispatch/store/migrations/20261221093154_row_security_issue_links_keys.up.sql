-- Validate the keys before the policy uses them.
alter table public.issue_links validate constraint issue_links_issue_project_fkey;
alter table public.issue_links validate constraint issue_links_target_project_fkey;
alter table public.issue_links validate constraint issue_links_project_key_present;
alter table public.issue_links validate constraint issue_links_target_project_key_present;
