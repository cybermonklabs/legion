-- Validate the keys before the policy uses them.
alter table public.issue_external_links validate constraint issue_external_links_issue_project_fkey;
alter table public.issue_external_links validate constraint issue_external_links_project_key_present;
